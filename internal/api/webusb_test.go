package api

import (
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestWebUSBRequiresAdministratorAndSameOrigin(t *testing.T) {
	handler := server.Handler()
	for _, tc := range []struct {
		key    string
		origin string
		want   int
	}{
		{"", "https://sidey.example", http.StatusUnauthorized},
		{adminKey, "https://other.example", http.StatusForbidden},
		{adminKey, "http://sidey.example", http.StatusForbidden},
	} {
		r := httptest.NewRequest(http.MethodGet, "https://sidey.example/api/v1/admin/usb-pairing", nil)
		r.Header.Set("Authorization", "Bearer "+tc.key)
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("origin %s: status %d, want %d", tc.origin, w.Code, tc.want)
		}
	}
}

func TestWebUSBRelaysFramesToPairingSocket(t *testing.T) {
	// macOS Unix-domain sockets have a short path limit.
	dir, err := os.MkdirTemp("/tmp", "sidey-usb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "pair.sock")
	t.Setenv("SIDEY_PAIRING_SOCKET", path)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	tcpServer := httptest.NewServer(server.Handler())
	defer tcpServer.Close()

	host := tcpServer.Listener.Addr().String()
	config, err := websocket.NewConfig("ws://"+host+"/api/v1/admin/usb-pairing", "https://"+host)
	if err != nil {
		t.Fatal(err)
	}
	config.Header.Set("Authorization", "Bearer "+adminKey)
	peerResult := make(chan error, 1)
	go func() {
		_ = listener.SetDeadline(time.Now().Add(5 * time.Second))
		conn, err := listener.AcceptUnix()
		if err != nil {
			peerResult <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write([]byte{0, 0, 0, 4, 'O', 1, 0xf2, 0x7e}); err != nil {
			peerResult <- err
			return
		}
		var answer [6]byte
		if _, err := io.ReadFull(conn, answer[:]); err != nil {
			peerResult <- err
			return
		}
		if binary.BigEndian.Uint32(answer[:4]) != 2 || answer[4] != 'A' || answer[5] != 1 {
			peerResult <- io.ErrUnexpectedEOF
			return
		}
		_, err = conn.Write([]byte{0, 0, 0, 2, 'F', 0})
		peerResult <- err
	}()

	ws, err := websocket.DialConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
	var msg []byte
	if err := websocket.Message.Receive(ws, &msg); err != nil || string(msg) != "O\x01\xf2\x7e" {
		t.Fatalf("open frame = %q: %v", msg, err)
	}
	if err := websocket.Message.Send(ws, []byte{'A', 1}); err != nil {
		t.Fatal(err)
	}
	if err := websocket.Message.Receive(ws, &msg); err != nil || string(msg) != "F\x00" {
		t.Fatalf("completion frame = %q: %v", msg, err)
	}
	if err := <-peerResult; err != nil {
		t.Fatal(err)
	}
}
