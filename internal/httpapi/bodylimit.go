package httpapi

import (
	"io"
	"net/http"
	"time"
)

// How slowly a client may send a request body: it gets defaultBodyGrace, plus
// one second for every minBodyRate bytes that have arrived.
//
// A rate rather than a fixed timeout, because the same rule has to suit a login
// and a 100 MB upload over a bad mobile connection. The rate is far below any
// connection somebody would upload over, but a client that stops sending, or
// drips a byte now and then, is cut off.
const (
	defaultBodyGrace = 30 * time.Second
	minBodyRate      = 1 << 10 // bytes per second
)

// limitSlowBodies closes connections whose request body stalls.
//
// http.Server has no setting that does this. ReadHeaderTimeout ends with the
// headers, and ReadTimeout is one fixed limit for every request, so a value that
// lets a large upload through would hardly limit anything else.
//
// It has to be the outermost middleware. The deadline is set through w, which
// must be the server's own ResponseWriter, and it must cover requests that are
// refused before anything reads their body, since net/http then waits for the
// rest of the body itself before it finishes the response.
func (s *Server) limitSlowBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			next.ServeHTTP(w, r)
			return
		}
		body := &pacedBody{
			ReadCloser: r.Body,
			conn:       http.NewResponseController(w),
			deadline:   time.Now().Add(s.bodyGrace),
		}
		// The error is ignored here and below: it only means that w has no
		// connection behind it, as with a recorder in a test.
		_ = body.conn.SetReadDeadline(body.deadline)

		// A copy, because net/http looks at the Body of its own request again
		// after the handler returns.
		r = r.WithContext(r.Context())
		r.Body = body
		next.ServeHTTP(w, r)
	})
}

// pacedBody moves the connection's read deadline forward as data arrives.
type pacedBody struct {
	io.ReadCloser
	conn     *http.ResponseController
	deadline time.Time
}

func (b *pacedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	// Not on the read that ends the body. net/http has then cleared the
	// deadline and watches the connection for the client going away; a new
	// deadline would look like that and cancel the request context, and with it
	// an assistant run that is still working.
	if n > 0 && err == nil {
		b.deadline = b.deadline.Add(time.Duration(n) * time.Second / minBodyRate)
		_ = b.conn.SetReadDeadline(b.deadline)
	}
	return n, err
}
