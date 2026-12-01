package transfer

import (
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"testing"

	"github.com/schollz/pake/v3"
	"github.com/schollz/progressbar/v3"

	"github.com/schollz/croc/v9/src/comm"
	"github.com/schollz/croc/v9/src/crypt"
	"github.com/schollz/croc/v9/src/message"
	"github.com/schollz/croc/v9/src/models"
)

// TestSendDataWorkers runs one sendData worker per relay port, as
// processMessage does, and checks the state they share: every byte is
// counted once, and the last worker to finish closes the file.
func TestSendDataWorkers(t *testing.T) {
	const chunk = models.TCP_BUFFER_SIZE / 2
	tests := []struct {
		description string
		ports       int
		size        int
		expected    int64 // TotalSent once every worker has returned
	}{
		{description: "empty file, one port", ports: 1, size: 0, expected: 0},
		{description: "empty file, three ports", ports: 3, size: 0, expected: 0},
		{description: "one byte, three ports", ports: 3, size: 1, expected: 1},
		{description: "exactly one chunk, three ports", ports: 3, size: chunk, expected: chunk},
		{description: "several chunks per worker, one port", ports: 1, size: 7*chunk + 5, expected: 7*chunk + 5},
		{description: "several chunks per worker and a partial last one", ports: 3, size: 7*chunk + 5, expected: 7*chunk + 5},
	}
	for _, tt := range tests {
		t.Run(tt.description, func(t *testing.T) {
			c := sendDataClient(t, tt.ports, tt.size)

			var wg sync.WaitGroup
			for i := range tt.ports {
				wg.Go(func() { c.sendData(i) })
			}
			wg.Wait()

			if c.TotalSent != tt.expected {
				t.Errorf("TotalSent: got %d, expected %d", c.TotalSent, tt.expected)
			}
			if err := c.fread.Close(); !errors.Is(err, os.ErrClosed) {
				t.Errorf("the file should be closed by the last worker, but closing it again gave %v", err)
			}
		})
	}
}

// sendDataClient is a sender with a file of size bytes open and one drained
// in-memory connection per relay port.
func sendDataClient(t *testing.T, ports, size int) *Client {
	t.Helper()
	fread, err := os.CreateTemp(t.TempDir(), "payload-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := fread.Close(); closeErr != nil && !errors.Is(closeErr, os.ErrClosed) {
			t.Error(closeErr)
		}
	})
	if _, err = fread.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}

	key, _, err := crypt.New([]byte("test-pass"), nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{
		Options: Options{NoCompress: true},
		Key:     key,
		conn:    make([]*comm.Comm, 16),
		bar:     progressbar.NewOptions64(int64(size), progressbar.OptionSetWriter(io.Discard)),
		mutex:   &sync.Mutex{},
		fread:   fread,
	}
	for i := range ports {
		c.Options.RelayPorts = append(c.Options.RelayPorts, strconv.Itoa(i))
		local, remote := net.Pipe()
		c.conn[i+1] = comm.New(local)
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			peer := comm.New(remote)
			for {
				if _, err := peer.Receive(); err != nil {
					return
				}
			}
		}()
		t.Cleanup(func() {
			if err := local.Close(); err != nil {
				t.Error(err)
			}
			<-drained
		})
	}
	return c
}

// TestProcessMessagePakeRelayFailure has the receiver complete the PAKE and
// then fail to reach the data relays. The failure must come back as an error
// naming every relay that failed, not as a panic in a connect goroutine.
func TestProcessMessagePakeRelayFailure(t *testing.T) {
	tests := []struct {
		description string
		hangUp      int // relays that accept and close at once
		refuse      int // relays with nothing listening
		expected    int // relay errors joined into the returned error
	}{
		{description: "one relay hangs up", hangUp: 1, expected: 1},
		{description: "every relay hangs up", hangUp: 3, expected: 3},
		{description: "nothing listening on any relay", refuse: 3, expected: 3},
		{description: "a mix of hang ups and refusals", hangUp: 2, refuse: 1, expected: 3},
	}
	for _, tt := range tests {
		t.Run(tt.description, func(t *testing.T) {
			const secret = "1234-relay-failure"
			receiver, err := pake.InitCurve([]byte(secret[5:]), 0, "p256")
			if err != nil {
				t.Fatal(err)
			}
			sender, err := pake.InitCurve([]byte(secret[5:]), 1, "p256")
			if err != nil {
				t.Fatal(err)
			}
			if err = sender.Update(receiver.Bytes()); err != nil {
				t.Fatal(err)
			}

			ports := make([]string, 0, tt.hangUp+tt.refuse)
			for range tt.hangUp {
				ports = append(ports, localPort(t, true))
			}
			for range tt.refuse {
				ports = append(ports, localPort(t, false))
			}
			c := &Client{
				Options: Options{
					SharedSecret:  secret,
					RelayAddress:  "localhost",
					RelayPassword: "testpw",
					RelayPorts:    ports,
				},
				Pake:  receiver,
				conn:  make([]*comm.Comm, 16),
				mutex: &sync.Mutex{},
			}

			err = c.processMessagePake(message.Message{Type: message.TypePAKE, Bytes: sender.Bytes(), Bytes2: []byte("12345678")})
			var joined interface{ Unwrap() []error }
			if !errors.As(err, &joined) {
				t.Fatalf("expected the joined relay errors, got %v", err)
			}
			if got := len(joined.Unwrap()); got != tt.expected {
				t.Errorf("relay errors: got %d, expected %d (%v)", got, tt.expected, err)
			}
		})
	}
}

// localPort returns a loopback port that either hangs up on every connection
// as soon as it is accepted, or, once this returns, has nothing listening.
func localPort(t *testing.T, hangUp bool) string {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if !hangUp {
		if err := ln.Close(); err != nil {
			t.Fatal(err)
		}
		return port
	}
	accepting := make(chan struct{})
	go func() {
		defer close(accepting)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return // the listener was closed
			}
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	t.Cleanup(func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
		<-accepting
	})
	return port
}
