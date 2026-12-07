package speech

// This file implements the small subset of Microsoft's Edge websocket protocol
// used by the Python baseline. It is intentionally standard-library-only so
// the production speech role has no Python or pip dependency.

import (
	"bufio"
	"bytes"
	"context"
	crand "crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/esas/supports-go/internal/config"
)

const (
	edgeTrustedClientToken = "6A5AA1D4EAFF4E9FB37E23D68491D6F4"
	edgeGECVersion         = "1-143.0.3650.75"
	edgeOrigin             = "chrome-extension://jdiccldimpdaibmpdkjnbmckianbfold"
	edgeUserAgent          = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36 Edg/143.0.0.0"
)

type EdgeTTS struct{ cfg *config.TTSSettings }

func NewEdgeTTS(cfg *config.TTSSettings) *EdgeTTS { return &EdgeTTS{cfg: cfg} }

func (p *EdgeTTS) Ready() string {
	if p.cfg == nil || p.cfg.Provider != "edge" {
		return "provider_not_configured"
	}
	return ""
}

func (p *EdgeTTS) Synthesize(ctx context.Context, text, voice, rate, volume string) (io.Reader, error) {
	if reason := p.Ready(); reason != "" {
		return nil, fmt.Errorf("%w: %s", ErrTTSNotReady, reason)
	}
	b, err := edgeSynthesize(ctx, text, voice, rate, volume, p.cfg.Timeout, p.cfg.MaxOutput)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: %w", ErrTTSTimeout, err)
		}
		if errors.Is(err, ErrTTSTooLarge) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrTTSProvider, err)
	}
	return bytes.NewReader(b), nil
}

func edgeSynthesize(ctx context.Context, text, voice, rate, volume string, timeout time.Duration, maxOutput int64) ([]byte, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	connectionID, err := edgeID()
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "wss", Host: "speech.platform.bing.com", Path: "/consumer/speech/synthesize/readaloud/edge/v1"}
	q := u.Query()
	q.Set("TrustedClientToken", edgeTrustedClientToken)
	q.Set("ConnectionId", connectionID)
	q.Set("Sec-MS-GEC", edgeGEC(time.Now()))
	q.Set("Sec-MS-GEC-Version", edgeGECVersion)
	u.RawQuery = q.Encode()
	conn, err := edgeDial(ctx, u, timeout)
	if err != nil {
		return nil, err
	}
	closed := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-closed:
		}
	}()
	defer close(closed)
	defer conn.Close()

	now := time.Now().UTC().Format("Mon Jan 02 2006 15:04:05 GMT+0000 (Coordinated Universal Time)")
	command := "X-Timestamp:" + now + "\r\nContent-Type:application/json; charset=utf-8\r\nPath:speech.config\r\n\r\n" +
		`{"context":{"synthesis":{"audio":{"metadataoptions":{"sentenceBoundaryEnabled":"false","wordBoundaryEnabled":"false"},"outputFormat":"audio-24khz-48kbitrate-mono-mp3"}}}}` + "\r\n"
	if err := edgeWriteFrame(conn, 1, []byte(command)); err != nil {
		return nil, err
	}
	lang := edgeVoiceLanguage(voice)
	ssml := "<speak version='1.0' xmlns='http://www.w3.org/2001/10/synthesis' xml:lang='" + html.EscapeString(lang) + "'><voice name='" + html.EscapeString(voice) + "'><prosody rate='" + html.EscapeString(rate) + "' volume='" + html.EscapeString(volume) + "'>" + html.EscapeString(text) + "</prosody></voice></speak>"
	ssmlMessage := "X-RequestId:" + connectionID + "\r\nContent-Type:application/ssml+xml\r\nX-Timestamp:" + now + "Z\r\nPath:ssml\r\n\r\n" + ssml
	if err := edgeWriteFrame(conn, 1, []byte(ssmlMessage)); err != nil {
		return nil, err
	}

	var audio bytes.Buffer
	for {
		opcode, payload, err := edgeReadFrame(conn)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		switch opcode {
		case 2:
			if len(payload) < 2 {
				return nil, errors.New("edge: malformed audio frame")
			}
			headerLen := int(binary.LittleEndian.Uint16(payload[:2]))
			if 2+headerLen > len(payload) {
				return nil, errors.New("edge: malformed audio header")
			}
			chunk := payload[2+headerLen:]
			if int64(audio.Len()+len(chunk)) > maxOutput {
				return nil, ErrTTSTooLarge
			}
			_, _ = audio.Write(chunk)
		case 1:
			headers, body := edgeMessage(payload)
			path := headers["Path"]
			if path == "turn.end" {
				return audio.Bytes(), nil // none at all is the service's to report
			}
			if path == "turn.error" || strings.Contains(strings.ToLower(string(body)), "error") {
				return nil, errors.New("edge: provider rejected synthesis")
			}
		case 8:
			return nil, errors.New("edge: provider closed the connection")
		}
	}
}

func edgeID() (string, error) {
	b := make([]byte, 16)
	if _, err := crand.Read(b); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

func edgeGEC(now time.Time) string {
	seconds := now.Unix() + 11644473600
	seconds -= seconds % 300
	ticks := seconds * 10_000_000
	h := sha256.Sum256([]byte(fmt.Sprintf("%d%s", ticks, edgeTrustedClientToken)))
	return fmt.Sprintf("%X", h[:])
}

func edgeVoiceLanguage(voice string) string {
	p := strings.Split(voice, "-")
	if len(p) >= 2 {
		return p[0] + "-" + p[1]
	}
	return "en-US"
}

func edgeDial(ctx context.Context, u url.URL, timeout time.Duration) (net.Conn, error) {
	d := net.Dialer{Timeout: timeout}
	dialAddress := u.Host
	if _, _, err := net.SplitHostPort(dialAddress); err != nil {
		dialAddress = net.JoinHostPort(u.Hostname(), "443")
	}
	tcp, err := d.DialContext(ctx, "tcp", dialAddress)
	if err != nil {
		return nil, err
	}
	tlsConn := tls.Client(tcp, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		tcp.Close()
		return nil, err
	}
	keyBytes := make([]byte, 16)
	if _, err := crand.Read(keyBytes); err != nil {
		tlsConn.Close()
		return nil, err
	}
	key := edgeBase64(keyBytes)
	_, _ = fmt.Fprintf(tlsConn, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nOrigin: %s\r\nUser-Agent: %s\r\nAccept-Encoding: gzip, deflate, br, zstd\r\nAccept-Language: en-US,en;q=0.9\r\nPragma: no-cache\r\nCache-Control: no-cache\r\nCookie: muid=%X;\r\n\r\n", u.RequestURI(), u.Host, key, edgeOrigin, edgeUserAgent, keyBytes)
	reader := bufio.NewReader(tlsConn)
	status, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(status, " 101 ") {
		tlsConn.Close()
		return nil, fmt.Errorf("edge: websocket upgrade failed (%s)", strings.TrimSpace(status))
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			tlsConn.Close()
			return nil, err
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	return &edgeBufferedConn{Conn: tlsConn, reader: reader}, nil
}

type edgeBufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *edgeBufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func edgeWriteFrame(conn net.Conn, opcode byte, payload []byte) error {
	frame := []byte{0x80 | opcode}
	switch n := len(payload); {
	case n < 126:
		frame = append(frame, byte(0x80|n))
	case n <= 65535:
		frame = append(frame, 0x80|126, byte(n>>8), byte(n))
	default:
		return errors.New("edge: websocket message too large")
	}
	mask := make([]byte, 4)
	if _, err := crand.Read(mask); err != nil {
		return err
	}
	frame = append(frame, mask...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	_, err := conn.Write(frame)
	return err
}

func edgeReadFrame(conn net.Conn) (byte, []byte, error) {
	header := make([]byte, 2)
	if _, err := io.ReadFull(conn, header); err != nil {
		return 0, nil, err
	}
	opcode := header[0] & 0x0f
	length := int64(header[1] & 0x7f)
	if length == 126 {
		var b [2]byte
		if _, err := io.ReadFull(conn, b[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint16(b[:]))
	} else if length == 127 {
		var b [8]byte
		if _, err := io.ReadFull(conn, b[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint64(b[:]))
	}
	if length > 64<<20 {
		return 0, nil, errors.New("edge: websocket frame too large")
	}
	mask := make([]byte, 0, 4)
	if header[1]&0x80 != 0 {
		mask = make([]byte, 4)
		if _, err := io.ReadFull(conn, mask); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, int(length))
	if _, err := io.ReadFull(conn, payload); err != nil {
		return 0, nil, err
	}
	for i := range payload {
		if len(mask) != 0 {
			payload[i] ^= mask[i%4]
		}
	}
	return opcode, payload, nil
}

func edgeMessage(payload []byte) (map[string]string, []byte) {
	sep := bytes.Index(payload, []byte("\r\n\r\n"))
	if sep < 0 {
		return map[string]string{}, payload
	}
	headers := map[string]string{}
	for _, line := range strings.Split(string(payload[:sep]), "\r\n") {
		key, value, ok := strings.Cut(line, ":")
		if ok {
			headers[key] = value
		}
	}
	return headers, payload[sep+4:]
}

func edgeBase64(b []byte) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var out strings.Builder
	for i := 0; i < len(b); i += 3 {
		v := uint(b[i]) << 16
		if i+1 < len(b) {
			v |= uint(b[i+1]) << 8
		}
		if i+2 < len(b) {
			v |= uint(b[i+2])
		}
		out.WriteByte(alphabet[(v>>18)&63])
		out.WriteByte(alphabet[(v>>12)&63])
		if i+1 < len(b) {
			out.WriteByte(alphabet[(v>>6)&63])
		} else {
			out.WriteByte('=')
		}
		if i+2 < len(b) {
			out.WriteByte(alphabet[v&63])
		} else {
			out.WriteByte('=')
		}
	}
	return out.String()
}
