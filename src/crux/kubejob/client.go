package kubejob

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/hivecommons/hive/crux/egressmark"
)

// do performs one authenticated API call and returns the response body.
// Non-2xx responses are errors carrying the status and the API's message.
func (l *Launcher) do(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	return l.doRead(ctx, method, path, body, func(r io.Reader) ([]byte, error) {
		return io.ReadAll(io.LimitReader(r, maxLogBytes+1))
	})
}

// doTail is do for a body that may outgrow maxLogBytes: it reads the body to
// its end and keeps only its last maxLogBytes, cut to start on a whole line.
// A pod log's last record (a claude stream-json result) is what a reader
// needs, so the head is what gets dropped (hivecommons/hive#22527).
func (l *Launcher) doTail(ctx context.Context, method, path string) ([]byte, error) {
	return l.doRead(ctx, method, path, nil, func(r io.Reader) ([]byte, error) {
		return readTail(r, maxLogBytes)
	})
}

// readTail reads r to EOF and returns its last max bytes. When bytes were
// dropped the result starts after the first newline, so no partial line
// leads it. Memory stays under max plus one read chunk however long r runs.
func readTail(r io.Reader, max int) ([]byte, error) {
	buf := make([]byte, 0, 2*max)
	chunk := make([]byte, 32<<10)
	dropped := false
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
			if len(buf) > max {
				// A single read can exceed max (or the buffer's capacity)
				// while buf is still short, so trim after appending rather
				// than slicing buf[len(buf)-max:] before it.
				buf = buf[:copy(buf, buf[len(buf)-max:])]
				dropped = true
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if len(buf) > max {
		buf = buf[len(buf)-max:]
		dropped = true
	}
	if dropped {
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		}
	}
	return buf, nil
}

func (l *Launcher) doRead(ctx context.Context, method, path string, body []byte, read func(io.Reader) ([]byte, error)) ([]byte, error) {
	client, err := l.client()
	if err != nil {
		return nil, err
	}
	server := l.APIServer
	if server == "" {
		server = DefaultAPIServer
	}
	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, server+path, rdr)
	if err != nil {
		return nil, err
	}
	if tok := l.token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if body != nil {
		contentType := "application/json"
		if method == http.MethodPatch {
			contentType = "application/merge-patch+json"
		}
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		out, _ := io.ReadAll(io.LimitReader(resp.Body, maxLogBytes+1))
		return nil, fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, apiMessage(out))
	}
	return read(resp.Body)
}

// patch sends a JSON merge patch to path.
func (l *Launcher) patch(ctx context.Context, path string, body []byte) error {
	_, err := l.do(ctx, http.MethodPatch, path, body)
	return err
}

// apiMessage pulls the human message out of a Kubernetes Status body, falling
// back to a trimmed raw body.
func apiMessage(raw []byte) string {
	var st struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &st) == nil && st.Message != "" {
		return st.Message
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

func (l *Launcher) token() string {
	path := l.TokenPath
	if path == "" {
		path = DefaultTokenPath
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// client returns the injected HTTP client, or one trusting the in-cluster CA.
func (l *Launcher) client() (*http.Client, error) {
	if l.HTTPClient != nil {
		return l.HTTPClient, nil
	}
	path := l.CAPath
	if path == "" {
		path = DefaultCAPath
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("kubejob: reading in-cluster CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("kubejob: in-cluster CA bundle contained no certificates")
	}
	l.HTTPClient = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, DialContext: egressmark.Dialer(0).DialContext}}
	return l.HTTPClient, nil
}
