package api

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

const pairingFrameLimit = 64*1024 + 2
const pairingSessionLimit = 3 * time.Minute

var webUSBSession sync.Mutex

func (s *Server) handleWebUSBPairing(w http.ResponseWriter, r *http.Request) {
	if !pairingOriginMatches(r) {
		s.writeError(w, http.StatusForbidden, "open pairing from the HTTPS Sidey dashboard")
		return
	}
	if !webUSBSession.TryLock() {
		s.writeError(w, http.StatusConflict, "a pairing session is already active")
		return
	}
	defer webUSBSession.Unlock()

	path := os.Getenv("SIDEY_PAIRING_SOCKET")
	if path == "" {
		path = "/run/sidey/pairing.sock"
	}
	server := websocket.Server{
		Handshake: func(_ *websocket.Config, _ *http.Request) error { return nil },
		Handler: func(ws *websocket.Conn) {
			ws.MaxPayloadBytes = pairingFrameLimit
			deadline := time.Now().Add(pairingSessionLimit)
			_ = ws.SetDeadline(deadline)
			ctx, cancel := context.WithDeadline(r.Context(), deadline)
			defer cancel()
			dialer := net.Dialer{Timeout: time.Second}
			local, err := dialer.DialContext(ctx, "unix", path)
			if err != nil {
				_ = websocket.Message.Send(ws, []byte("E\x00The host pairing service is unavailable."))
				return
			}
			defer local.Close()
			_ = local.SetDeadline(deadline)
			relayPairing(ws, local)
		},
	}
	server.ServeHTTP(w, r)
}

func pairingOriginMatches(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && origin.Scheme == "https" && origin.User == nil &&
		origin.Path == "" && origin.RawQuery == "" && origin.Fragment == "" &&
		strings.EqualFold(origin.Host, r.Host)
}

func relayPairing(ws *websocket.Conn, local net.Conn) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer local.Close()
		var size [4]byte
		for {
			var frame []byte
			if err := websocket.Message.Receive(ws, &frame); err != nil || len(frame) < 2 || len(frame) > pairingFrameLimit {
				return
			}
			binary.BigEndian.PutUint32(size[:], uint32(len(frame)))
			if _, err := (&net.Buffers{size[:], frame}).WriteTo(local); err != nil {
				return
			}
		}
	}()
	defer func() {
		ws.Close()
		<-done
	}()

	var size [4]byte
	for {
		if _, err := io.ReadFull(local, size[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(size[:])
		if n < 2 || n > pairingFrameLimit {
			return
		}
		frame := make([]byte, n)
		if _, err := io.ReadFull(local, frame); err != nil {
			return
		}
		if err := websocket.Message.Send(ws, frame); err != nil {
			return
		}
		if frame[0] == 'E' || frame[0] == 'F' {
			return
		}
	}
}
