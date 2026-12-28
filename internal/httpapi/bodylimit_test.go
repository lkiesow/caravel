package httpapi

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// countingReader records how much of a body was read.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func TestOversizedLoginBodyIsRefusedWithoutBeingRead(t *testing.T) {
	ts := newTestServer(t)

	body := &countingReader{r: io.MultiReader(
		strings.NewReader(`{"password":"x","username":"`),
		strings.NewReader(strings.Repeat("A", 16*maxJSONBodyBytes)),
		strings.NewReader(`"}`),
	)}
	w := httptest.NewRecorder()
	ts.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/auth/login", body))

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized login = %d, want 413 (body: %s)", w.Code, w.Body.String())
	}
	// MaxBytesReader reads one byte more than the limit, to tell a body of
	// exactly that size from a larger one.
	if body.n > maxJSONBodyBytes+1 {
		t.Errorf("read %d bytes of the body, want at most %d", body.n, maxJSONBodyBytes+1)
	}
}

func TestJSONBodyJustUnderTheLimitIsRead(t *testing.T) {
	ts := newTestServer(t)

	const frame = `{"username":"","password":"x"}`
	body := `{"username":"` + strings.Repeat("A", maxJSONBodyBytes-len(frame)) + `","password":"x"}`
	if w := ts.do(http.MethodPost, "/api/auth/login", nil, body); w.Code != http.StatusUnauthorized {
		t.Errorf("login with a body of %d bytes = %d, want 401 (body: %s)", len(body), w.Code, w.Body.String())
	}
}

// The second path refuses the request before reading the body, in which case
// it is net/http that would wait for the rest of it.
func TestStalledBodyClosesTheConnection(t *testing.T) {
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/api/auth/login", http.StatusRequestTimeout},
		{"/api/trips", http.StatusUnauthorized},
	} {
		t.Run(tc.path, func(t *testing.T) {
			ts := newTestServer(t)
			ts.bodyGrace = 100 * time.Millisecond
			srv := ts.liveServer(t)

			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			// Fails the test instead of hanging it when nothing closes the
			// connection.
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\n{\"username\":", tc.path)

			br := bufio.NewReader(conn)
			resp, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatalf("no answer to a stalled request: %v", err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.want)
			}
			if _, err := br.ReadByte(); err != io.EOF {
				t.Errorf("connection after the answer: %v, want it closed (EOF)", err)
			}
		})
	}
}

// An upload may take much longer than the grace period as long as data keeps
// arriving.
func TestSlowButSteadyUploadSucceeds(t *testing.T) {
	ts := newTestServer(t)
	ts.bodyGrace = 300 * time.Millisecond
	cookie := ts.login("alice")
	tripID := ts.createTrip(cookie, "Slow")
	srv := ts.liveServer(t)

	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	part, err := mw.CreateFormFile("file", "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(bytes.Repeat([]byte("caravel "), 8<<10))
	mw.Close()

	pr, pw := io.Pipe()
	go func() {
		for chunk := form.Next(8 << 10); len(chunk) > 0; chunk = form.Next(8 << 10) {
			if _, err := pw.Write(chunk); err != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		pw.Close()
	}()

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/trips/"+tripID+"/files", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(cookie)
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("slow upload: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(resp.Body)
		t.Errorf("slow upload = %d, want 201 (body: %s)", resp.StatusCode, msg)
	}
	if took := time.Since(start); took < 2*ts.bodyGrace {
		t.Errorf("upload took %v, too fast to show anything with a grace of %v", took, ts.bodyGrace)
	}
}

// An assistant run takes minutes after its small request body has arrived. A
// deadline set once the body is complete would cancel its context.
func TestHandlerMayOutliveTheBodyDeadline(t *testing.T) {
	s := &Server{bodyGrace: 50 * time.Millisecond}
	srv := httptest.NewServer(s.limitSlowBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v map[string]string
		if err := readJSON(r, &v); err != nil {
			writeBodyError(w, err, err.Error())
			return
		}
		select {
		case <-r.Context().Done():
			writeError(w, http.StatusInternalServerError, "context cancelled")
		case <-time.After(6 * s.bodyGrace):
			w.WriteHeader(http.StatusNoContent)
		}
	})))
	defer srv.Close()

	resp, err := http.Post(srv.URL, "application/json", strings.NewReader(`{"a":"b"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status = %d, want 204: the handler was interrupted", resp.StatusCode)
	}
}
