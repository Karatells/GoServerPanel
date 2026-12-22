package pki

import (
	"crypto/x509"
	"os"
	"testing"
	"time"

	"goserverpanel/internal/store"
)

func TestImportClientCRL(t *testing.T) {
	p := New(t.TempDir())
	ca, err := p.CreateCA("t", "t", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := p.Issue(ca.ID, "a.example", nil, 30)
	if err != nil {
		t.Fatal(err)
	}
	cp, kp, _ := p.Paths(srv.Serial)
	cert, _ := os.ReadFile(cp)
	key, _ := os.ReadFile(kp)
	other := New(t.TempDir())
	m, err := other.ImportCert(string(cert), string(key))
	if err != nil || m.CAID != ExternalCAID || m.Domain != "a.example" {
		t.Fatal(m, err)
	}
	if _, err := other.ImportCert(string(cert), string(key)); err == nil {
		t.Fatal("повтор должен отклоняться")
	}
	cl, err := p.IssueClient(ca.ID, "Иван", 10)
	if err != nil || cl.Kind != KindClient {
		t.Fatal(err)
	}
	c, err := readCert(func() string { a, _, _ := p.Paths(cl.Serial); return a }())
	if err != nil || len(c.ExtKeyUsage) != 1 || c.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Fatal("не клиентский", err)
	}
	cp2, kp2, _ := p.Paths(cl.Serial)
	cert, _ = os.ReadFile(cp2)
	key, _ = os.ReadFile(kp2)
	if _, err := other.ImportCert(string(cert), string(key)); err == nil {
		t.Fatal("клиентский нельзя ставить на сайт")
	}
	cl.Revoked, cl.RevokedAt = true, time.Now()
	caPath, crl, err := p.ClientCAFiles(ca.ID, []store.CertMeta{cl})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{caPath, crl} {
		if _, err := os.Stat(f); err != nil {
			t.Fatal(err)
		}
	}
}
