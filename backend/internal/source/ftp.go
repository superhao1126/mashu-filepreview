package source

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jlaffaye/ftp"
	"golang.org/x/text/encoding/ianaindex"
)

type cancelConn struct {
	net.Conn
	stop func() bool
}

func (c *cancelConn) Close() error {
	c.stop()
	return c.Conn.Close()
}

type ftpBody struct {
	io.ReadCloser
	client *ftp.ServerConn
	cancel context.CancelFunc
	once   sync.Once
	err    error
}

func (b *ftpBody) Close() error {
	b.once.Do(func() {
		defer b.cancel()
		b.err = errors.Join(b.ReadCloser.Close(), b.client.Quit())
	})
	return b.err
}

func (c *Client) getFTP(parent context.Context, u *url.URL) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	success := false
	defer func() {
		if !success {
			cancel()
		}
	}()
	params := u.Query()
	user, password := params.Get("ftp.username"), params.Get("ftp.password")
	if user == "" {
		user, password = "anonymous", "anonymous"
	}
	filename := u.Path
	for _, value := range []string{user, password, filename} {
		if strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return nil, ErrInvalidURL
		}
	}
	encoding := params.Get("ftp.control.encoding")
	legacyEncoding := encoding != "" && !strings.EqualFold(encoding, "utf8") && !strings.EqualFold(encoding, "utf-8")
	if legacyEncoding {
		codec, err := ianaindex.MIME.Encoding(encoding)
		if err != nil || codec == nil {
			return nil, ErrInvalidURL
		}
		for _, value := range []*string{&filename, &user, &password} {
			encoded, err := codec.NewEncoder().String(*value)
			if err != nil {
				return nil, ErrInvalidURL
			}
			*value = encoded
		}
	}
	port := u.Port()
	if override := params.Get("ftp.control.port"); override != "" {
		port = override
	}
	if port == "" {
		port = "21"
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return nil, ErrInvalidURL
	}
	var serverIP string
	dial := func(network, address string) (net.Conn, error) {
		var conn net.Conn
		var err error
		if serverIP == "" {
			conn, err = c.dialContext(ctx, network, address)
		} else {
			// Passive data connections are pinned to the validated control server.
			_, dataPort, splitErr := net.SplitHostPort(address)
			if splitErr != nil {
				return nil, splitErr
			}
			conn, err = (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, net.JoinHostPort(serverIP, dataPort))
		}
		if err != nil {
			return nil, err
		}
		serverIP, _, _ = net.SplitHostPort(conn.RemoteAddr().String())
		deadline, _ := ctx.Deadline()
		conn.SetDeadline(deadline)
		return &cancelConn{Conn: conn, stop: context.AfterFunc(ctx, func() { conn.Close() })}, nil
	}
	client, err := ftp.Dial(net.JoinHostPort(u.Hostname(), port), ftp.DialWithDialFunc(dial),
		ftp.DialWithContext(ctx), ftp.DialWithDisabledUTF8(legacyEncoding), ftp.DialWithTrustPasvIP(false))
	if err != nil {
		return nil, err
	}
	defer func() {
		if !success {
			client.Quit()
		}
	}()
	if err := client.Login(user, password); err != nil {
		return nil, err
	}
	body, err := client.Retr(filename)
	if err != nil {
		return nil, err
	}
	success = true
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
		Body: &ftpBody{ReadCloser: body, client: client, cancel: cancel}, Request: &http.Request{URL: u}}, nil
}
