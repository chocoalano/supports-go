package httpapi

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// sendThenListen sends a whole request before it reads anything, as many clients do, and returns the
// answer. A server that refuses and closes while the upload is still arriving gives such a client
// a broken connection instead of the refusal.
func sendThenListen(t *testing.T, server *httptest.Server, key string, size int) (int, string) {
	t.Helper()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	head := fmt.Sprintf("POST /api/v1/face/verify-image HTTP/1.1\r\nHost: x\r\nX-API-Key: %s\r\n"+
		"Content-Type: multipart/form-data; boundary=b\r\nContent-Length: %d\r\n\r\n", key, size)
	if _, err := conn.Write(append([]byte(head), bytes.Repeat([]byte("a"), size)...)); err != nil {
		t.Fatalf("the upload was cut off: %v", err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer to the upload: %v", err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(body)
}

func TestARefusalReachesAClientThatIsStillUploading(t *testing.T) {
	env := map[string]string{"FSA_API_KEYS": "laravel:secret", "FSA_CHALLENGE_SECRET": "x", "FSA_RATE_LIMIT_PER_MINUTE": "1"}
	server := httptest.NewServer(newTestServer(t, env, "face"))
	defer server.Close()
	const size = 6 << 20

	if status, body := sendThenListen(t, server, "wrong", size); status != 401 {
		t.Errorf("wrong key: %d %s", status, body)
	}
	sendThenListen(t, server, "secret", size) // spends the allowance
	if status, body := sendThenListen(t, server, "secret", size); status != 429 || !strings.Contains(body, "rate_limited") {
		t.Errorf("over the limit: %d %s", status, body)
	}
}

// A client that asked first (`Expect: 100-continue`) has sent nothing yet: it is refused without
// being told to send the upload.
func TestARefusalDoesNotInviteAnUploadThatWasNotSent(t *testing.T) {
	server := httptest.NewServer(newTestServer(t, base, "face"))
	defer server.Close()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(conn, "POST /api/v1/face/verify-image HTTP/1.1\r\nHost: x\r\nX-API-Key: wrong\r\n"+
		"Content-Type: multipart/form-data; boundary=b\r\nContent-Length: 6291456\r\nExpect: 100-continue\r\n\r\n")
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(line, "401") {
		t.Fatalf("first line %q, %v; want the 401 at once", line, err)
	}
}
