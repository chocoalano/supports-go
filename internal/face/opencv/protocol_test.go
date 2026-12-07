//go:build opencv

package opencv

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Security finding S2-04, second layer: even a file that gets past the container check must not
// make the decoder open a network connection.
func TestCaptureDoesNotFollowAFileOntoTheNetwork(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var connections atomic.Int32
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			c.Close()
		}
	}()
	playlist := filepath.Join(t.TempDir(), "clip.m3u8")
	body := fmt.Sprintf("#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXTINF:1,\nhttp://%s/segment.ts\n#EXT-X-ENDLIST\n", listener.Addr())
	if err := os.WriteFile(playlist, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if capture, err := openCapture(playlist); err == nil {
		capture.Close()
	}
	time.Sleep(300 * time.Millisecond)
	if n := connections.Load(); n != 0 {
		t.Fatalf("the decoder opened %d connection(s) named by the file", n)
	}
}
