package pki

// Загруженные и клиентские сертификаты, файл CRL для nginx.

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"goserverpanel/internal/store"
)

const (
	// ExternalCAID помечает сертификаты, выпущенные не панелью.
	ExternalCAID = "external"
	// KindClient — сертификат посетителя (mTLS), не годится для сайта.
	KindClient = "client"
)

// ImportCert принимает готовый сертификат с цепочкой и ключом.
func (p *PKI) ImportCert(certPEM, keyPEM string) (store.CertMeta, error) {
	var meta store.CertMeta
	if len(certPEM) > maxPEMSize || len(keyPEM) > maxPEMSize {
		return meta, errors.New("файл слишком большой")
	}
	if _, err := parsePrivateKey([]byte(keyPEM)); err != nil {
		return meta, err
	}
	pair, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		return meta, fmt.Errorf("сертификат и ключ не подходят друг к другу: %w", err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return meta, err
	}
	if time.Now().After(leaf.NotAfter) {
		return meta, errors.New("срок действия сертификата истёк")
	}
	if len(leaf.ExtKeyUsage) > 0 {
		ok := false
		for _, u := range leaf.ExtKeyUsage {
			ok = ok || u == x509.ExtKeyUsageServerAuth || u == x509.ExtKeyUsageAny
		}
		if !ok {
			return meta, errors.New("это не серверный сертификат")
		}
	}
	names := append([]string{}, leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		names = append(names, ip.String())
	}
	domain := leaf.Subject.CommonName
	if len(names) > 0 {
		domain = names[0]
	}
	if domain == "" {
		return meta, errors.New("в сертификате нет ни одного имени")
	}
	var chain []byte
	for _, der := range pair.Certificate {
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	serial := leaf.SerialNumber.Text(16)
	if !isHex(serial) {
		serial = strings.ToLower(strings.ReplaceAll(fingerprint(leaf.Raw), ":", ""))[:32]
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	dir := filepath.Join(p.dir, "issued", serial)
	if _, err := os.Stat(dir); err == nil {
		return meta, errors.New("этот сертификат уже добавлен")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return meta, err
	}
	if err := os.WriteFile(filepath.Join(dir, "fullchain.pem"), chain, 0o644); err != nil {
		return meta, err
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), []byte(keyPEM), 0o600); err != nil {
		return meta, err
	}
	return store.CertMeta{Serial: serial, CAID: ExternalCAID, Domain: domain, SANs: names, NotBefore: leaf.NotBefore, NotAfter: leaf.NotAfter}, nil
}

// IssueClient выпускает сертификат посетителя.
func (p *PKI) IssueClient(caID, name string, days int) (store.CertMeta, error) {
	var meta store.CertMeta
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 || strings.ContainsAny(name, "\r\n\t/") {
		return meta, errors.New("имя владельца: от 1 до 64 символов")
	}
	if days < 1 || days > 1825 {
		days = 365
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	caCert, caKey, err := p.loadCA(caID)
	if err != nil {
		return meta, err
	}
	now := time.Now()
	if now.After(caCert.NotAfter) {
		return meta, errors.New("срок действия выбранного CA истёк")
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return meta, err
	}
	serial, err := randSerial()
	if err != nil {
		return meta, err
	}
	notAfter := now.AddDate(0, 0, days)
	if notAfter.After(caCert.NotAfter) {
		notAfter = caCert.NotAfter
	}
	tpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: name}, NotBefore: now.Add(-5 * time.Minute), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		return meta, err
	}
	hexSerial := serial.Text(16)
	dir := filepath.Join(p.dir, "issued", hexSerial)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return meta, err
	}
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caCert.Raw})...)
	if err := os.WriteFile(filepath.Join(dir, "fullchain.pem"), chain, 0o644); err != nil {
		return meta, err
	}
	if err := writePEM(filepath.Join(dir, "key.pem"), "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(key), 0o600); err != nil {
		return meta, err
	}
	return store.CertMeta{Serial: hexSerial, CAID: caID, Kind: KindClient, Domain: name, SANs: []string{}, NotBefore: tpl.NotBefore, NotAfter: notAfter}, nil
}

// ClientCAFiles пишет свежий CRL и возвращает пути для ssl_client_certificate и ssl_crl.
func (p *PKI) ClientCAFiles(caID string, certs []store.CertMeta) (ca, crl string, err error) {
	dir, err := p.caDir(caID)
	if err != nil {
		return "", "", err
	}
	data, err := p.CRL(caID, certs)
	if err != nil {
		return "", "", err
	}
	crl = filepath.Join(dir, "crl.pem")
	tmp := crl + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return "", "", err
	}
	if err := os.Rename(tmp, crl); err != nil {
		return "", "", err
	}
	return filepath.Join(dir, "ca.crt"), crl, nil
}

// CRLAge — сколько прошло с записи файла CRL.
func (p *PKI) CRLAge(caID string) time.Duration {
	dir, err := p.caDir(caID)
	if err != nil {
		return 0
	}
	st, err := os.Stat(filepath.Join(dir, "crl.pem"))
	if err != nil {
		return 1 << 62
	}
	return time.Since(st.ModTime())
}
