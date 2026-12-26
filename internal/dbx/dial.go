package dbx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"syscall"
	"time"
)

// DialCommand — первый аргумент, с которым панель запускает саму себя помощником подключения.
const DialCommand = "__dbdial"

// PostgreSQL пускает через сокет только своего системного пользователя (peer), а панель работает от root.
// Помощник становится этим пользователем, открывает сокет, передаёт его панели и завершается:
// сервер запоминает, кто подключался, в момент подключения. Пароли и pg_hba.conf не нужны.

// DialHelper выполняется в дочернем процессе: args — uid, gid и путь сокета. Сокет уходит в дескриптор 3.
func DialHelper(args []string) error {
	if len(args) != 3 {
		return errors.New("нужны uid, gid и путь")
	}
	uid, err1 := strconv.Atoi(args[0])
	gid, err2 := strconv.Atoi(args[1])
	if err1 != nil || err2 != nil || uid <= 0 || gid <= 0 {
		return errors.New("некорректный пользователь")
	}
	if err := syscall.Setgroups([]int{gid}); err != nil {
		return err
	}
	if err := syscall.Setgid(gid); err != nil {
		return err
	}
	if err := syscall.Setuid(uid); err != nil {
		return err
	}
	c, err := net.DialTimeout("unix", args[2], 5*time.Second)
	if err != nil {
		return err
	}
	f, err := c.(*net.UnixConn).File()
	if err != nil {
		return err
	}
	return syscall.Sendmsg(3, []byte{1}, syscall.UnixRights(int(f.Fd())), nil, 0)
}

// dialAs открывает сокет от имени системного пользователя.
func dialAs(ctx context.Context, username, path string) (net.Conn, error) {
	u, err := user.Lookup(username)
	if err != nil {
		return nil, fmt.Errorf("нет системного пользователя %s", username)
	}
	if u.Uid == strconv.Itoa(os.Geteuid()) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	mine, theirs := os.NewFile(uintptr(fds[0]), "dial"), os.NewFile(uintptr(fds[1]), "dial")
	defer mine.Close()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/proc/self/exe", DialCommand, u.Uid, u.Gid, path)
	cmd.Env = []string{}
	cmd.Dir = "/"
	cmd.ExtraFiles = []*os.File{theirs}
	out, err := cmd.CombinedOutput()
	theirs.Close()
	if err != nil {
		if len(out) > 0 {
			return nil, errors.New(string(out))
		}
		return nil, err
	}
	buf, oob := make([]byte, 1), make([]byte, syscall.CmsgSpace(4))
	n, on, _, _, err := syscall.Recvmsg(int(mine.Fd()), buf, oob, syscall.MSG_CMSG_CLOEXEC)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	msgs, err := syscall.ParseSocketControlMessage(oob[:on])
	if err != nil || len(msgs) == 0 {
		return nil, errors.New("помощник не передал сокет")
	}
	got, err := syscall.ParseUnixRights(&msgs[0])
	if err != nil || len(got) == 0 {
		return nil, errors.New("помощник не передал сокет")
	}
	f := os.NewFile(uintptr(got[0]), "pg")
	defer f.Close()
	return net.FileConn(f)
}
