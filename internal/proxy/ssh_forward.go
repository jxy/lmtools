package proxy

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// A listener check before dialing can go stale. Match the accepted end
// of this exact connection before handing it to the HTTP transport.
func dialSSHForward(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		return nil, errors.New("SSH forward requires a provider at 127.0.0.1")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	if err := verifySSHPeer(ctx, conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func verifySSHPeer(ctx context.Context, conn net.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	remote := conn.RemoteAddr().String()
	cmd := exec.CommandContext(ctx, "lsof", "-nP", "-a", "-u", strconv.Itoa(os.Getuid()), "-c", "/^ssh$/", "-iTCP@"+remote, "-sTCP:ESTABLISHED", "-Fn")
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin:/usr/sbin"}
	lines, err := cmd.Output()
	if err != nil {
		return errors.New("cannot verify SSH forward with lsof")
	}
	peer := []byte("n" + remote + "->" + conn.LocalAddr().String())
	for line := range bytes.Lines(lines) {
		if bytes.Equal(bytes.TrimSpace(line), peer) {
			return nil
		}
	}
	return errors.New("provider connection does not belong to this user's SSH forward")
}
