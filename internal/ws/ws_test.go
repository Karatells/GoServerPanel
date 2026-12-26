package ws

import (
	"bufio"
	"io"
	"net"
	"testing"
)

// После ответа на кадр закрытия сервер не должен слать данные.
func TestNoDataAfterClose(t *testing.T) {
	srv, cli := net.Pipe()
	defer cli.Close()
	c := &Conn{c: srv, br: bufio.NewReader(srv)}
	got := make(chan []byte, 1)
	go func() {
		_, _ = cli.Write([]byte{0x80 | opClose, 0x80, 0, 0, 0, 0}) // маскированный пустой close
		b, _ := io.ReadAll(cli)
		got <- b
	}()
	if _, _, err := c.ReadMessage(); err != io.EOF {
		t.Fatalf("ReadMessage: %v, ожидался io.EOF", err)
	}
	if err := c.WriteText("late"); err == nil {
		t.Error("запись после close должна вернуть ошибку")
	}
	c.Close()
	if b := <-got; len(b) != 2 || b[0] != 0x80|opClose {
		t.Errorf("клиент получил % x, ожидался только кадр close", b)
	}
}
