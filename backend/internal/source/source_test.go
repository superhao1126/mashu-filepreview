package source

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestSourcePolicyAndURLValidation(t *testing.T) {
	for _, raw := range []string{"file:///etc/passwd", "http://example.com:0/a.txt", "http://example.com:65536/a.txt",
		"http://user:password@example.com/a.txt", "http://[fe80::1%25en0]/a.txt", "http://example.com/a.txt#fragment", "http://example.com/\n"} {
		if _, err := ParseURL(raw); err == nil {
			t.Errorf("invalid source accepted: %q", raw)
		}
	}
	for _, host := range []string{"https://example.com", "example.com:8080", "*.example.com", "example.com/path", "bad..example"} {
		if _, err := New([]string{host}, time.Second); err == nil {
			t.Errorf("invalid allowed host accepted: %s", host)
		}
	}
	for _, address := range []string{"127.0.0.1", "::1", "10.0.0.1", "192.168.1.2", "fc00::1", "100.64.0.1", "::ffff:127.0.0.1"} {
		if allowedIP(netip.MustParseAddr(address), false) {
			t.Errorf("default policy allowed %s", address)
		}
	}
	for _, address := range []string{"169.254.169.254", "fe80::1", "0.0.0.0", "::", "224.0.0.1"} {
		if allowedIP(netip.MustParseAddr(address), true) {
			t.Errorf("trusted policy allowed metadata/multicast/unspecified %s", address)
		}
	}
	if !allowedIP(netip.MustParseAddr("192.168.1.2"), true) || !allowedIP(netip.MustParseAddr("1.1.1.1"), false) {
		t.Fatal("valid trusted/private or public address rejected")
	}
}

func TestRedirectDropsSourceCredentials(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Referer") != "" {
			t.Error("source credentials crossed origin")
		}
		fmt.Fprint(w, "ok")
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/file.txt", 302)
	}))
	defer origin.Close()
	client, _ := New([]string{"127.0.0.1"}, time.Second)
	u, _ := ParseURL(origin.URL + "/file.txt?basic.name=user&basic.pass=password")
	response, err := client.Get(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
}

func TestFTPDownloadsAndEncoding(t *testing.T) {
	for _, test := range []struct {
		name, user, password, encoding string
	}{
		{"anonymous", "anonymous", "anonymous", "utf8"},
		{"authenticated", "user", "secret", "GBK"},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			finished := make(chan error, 1)
			go func() {
				finished <- serveFTP(listener, test.user, test.password, test.encoding)
			}()
			_, port, _ := net.SplitHostPort(listener.Addr().String())
			params := url.Values{"ftp.control.port": {port}, "ftp.control.encoding": {test.encoding}}
			if test.name != "anonymous" {
				params.Set("ftp.username", test.user)
				params.Set("ftp.password", test.password)
			}
			client, _ := New([]string{"127.0.0.1"}, 2*time.Second)
			u, _ := ParseURL("ftp://127.0.0.1/合同.txt?" + params.Encode())
			response, err := client.Get(context.Background(), u)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(response.Body)
			closeErr := response.Body.Close()
			if err != nil || closeErr != nil || string(data) != "FTP 合同内容" {
				t.Fatalf("FTP body: %q, %v, %v", data, err, closeErr)
			}
			if err := <-finished; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Exercise a real control/data socket exchange, including anonymous login and GBK paths.
func serveFTP(listener net.Listener, user, password, encoding string) error {
	conn, err := listener.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	fmt.Fprint(conn, "220 test FTP\r\n")
	var data net.Listener
	defer func() {
		if data != nil {
			data.Close()
		}
	}()
	expectedPath := "/合同.txt"
	if encoding == "GBK" {
		expectedPath, _ = simplifiedchinese.GBK.NewEncoder().String(expectedPath)
	}
	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		command, argument, _ := strings.Cut(scanner.Text(), " ")
		switch command {
		case "USER":
			if argument != user {
				return errors.New("unexpected FTP user")
			}
			fmt.Fprint(conn, "331 password required\r\n")
		case "PASS":
			if argument != password {
				return errors.New("unexpected FTP password")
			}
			fmt.Fprint(conn, "230 logged in\r\n")
		case "FEAT":
			fmt.Fprint(conn, "211-Features\r\n UTF8\r\n211 End\r\n")
		case "TYPE", "OPTS":
			fmt.Fprint(conn, "200 ok\r\n")
		case "EPSV":
			data, err = net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				return err
			}
			_, port, _ := net.SplitHostPort(data.Addr().String())
			number, _ := strconv.Atoi(port)
			fmt.Fprintf(conn, "229 Entering Extended Passive Mode (|||%d|)\r\n", number)
		case "RETR":
			if argument != expectedPath {
				return fmt.Errorf("unexpected FTP path: %q", argument)
			}
			fmt.Fprint(conn, "150 opening data\r\n")
			transfer, err := data.Accept()
			if err != nil {
				return err
			}
			fmt.Fprint(transfer, "FTP 合同内容")
			transfer.Close()
			fmt.Fprint(conn, "226 transfer complete\r\n")
		case "QUIT":
			fmt.Fprint(conn, "221 bye\r\n")
			return nil
		default:
			return fmt.Errorf("unexpected FTP command: %s", command)
		}
	}
	return scanner.Err()
}

func TestFTPRejectsControlInjection(t *testing.T) {
	client, _ := New([]string{"127.0.0.1"}, time.Second)
	for _, raw := range []string{"ftp://127.0.0.1/a.txt?ftp.username=user%0D%0AQUIT", "ftp://127.0.0.1/a%0A.txt", "ftp://127.0.0.1/a.txt?ftp.control.port=invalid"} {
		u, _ := ParseURL(raw)
		if _, err := client.Get(context.Background(), u); !errors.Is(err, ErrInvalidURL) {
			t.Errorf("FTP injection not rejected: %s %v", raw, err)
		}
	}
}
