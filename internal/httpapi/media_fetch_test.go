package httpapi

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"caravel/internal/safefetch"
)

// loopbackImages is a fetcher that may reach an httptest server, which the
// production policy refuses.
func loopbackImages() *imageFetcher {
	return newImageFetcher(safefetch.AllowPrivateForTests())
}

// Fetching an image from a URL, and the header that decides whether it works.
//
// upload.wikimedia.org answers the default Go User-Agent with 403 -- their
// published policy, not a rate limit -- so the first cover the assistant
// found on Wikipedia could not be downloaded even though the same URL opened
// fine in a browser. The server below behaves the way theirs does.
func TestFetchImageIdentifiesItselfToHostsThatInsist(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 20, G: 120, B: 200, A: 255})
	var body bytes.Buffer
	if err := png.Encode(&body, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}

	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("User-Agent")
		if seen == "" || strings.HasPrefix(seen, "Go-http-client/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(body.Bytes())
	}))
	defer srv.Close()

	if _, err := loopbackImages().Fetch(context.Background(), srv.URL+"/cover.png"); err != nil {
		t.Fatalf("fetch: %v (User-Agent was %q)", err, seen)
	}
	if !strings.Contains(seen, "Caravel") {
		t.Errorf("User-Agent = %q, want one that names this application", seen)
	}
}

// paddedPNG is a valid little PNG followed by n bytes of nothing. Decoders
// ignore whatever trails IEND, so this is an image of an arbitrary size
// without the cost of actually encoding one -- which is what lets the two
// tests below sit either side of the limit cheaply.
func paddedPNG(t *testing.T, n int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 20, G: 120, B: 200, A: 255})
	var body bytes.Buffer
	if err := png.Encode(&body, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	body.Write(make([]byte, n))
	return body.Bytes()
}

func serveBytes(t *testing.T, body []byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		// The write is expected to fail once the fetcher stops reading at the
		// limit, so the error is deliberately not reported.
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/cover.png"
}

// A 20MB image used to be refused outright: the cap was 15MB, even though the
// image is downscaled to imaging.MaxDimension and re-encoded before storage,
// so the size of what arrives says nothing about the size of what is kept.
// Reported from the location editor, where picking a photo off the web failed
// with "image exceeds maximum size of 15728640 bytes".
func TestFetchImageAcceptsAnImageOverTheOldLimit(t *testing.T) {
	res, err := loopbackImages().Fetch(context.Background(), serveBytes(t, paddedPNG(t, 20<<20)))
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(res.Data) > 1<<20 {
		t.Errorf("stored %d bytes; the downscale and re-encode should have made this tiny", len(res.Data))
	}
}

func TestFetchImageStillRefusesAnImageOverTheLimit(t *testing.T) {
	_, err := loopbackImages().Fetch(context.Background(), serveBytes(t, paddedPNG(t, maxImageUploadBytes+1)))
	if err == nil {
		t.Fatal("the fetcher accepted a body over maxImageUploadBytes")
	}
	if !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Errorf("error = %q, want the size limit rather than something incidental", err)
	}
}

// The guard itself is tested in internal/safefetch. These check that it is
// actually in front of the image fetcher, with the policy a server gets when
// nobody asks for anything else.
func TestFetchImageRefusesPrivateAddresses(t *testing.T) {
	f := newImageFetcher(safefetch.Policy{})
	for _, target := range []string{
		serveBytes(t, paddedPNG(t, 0)), // loopback, and it would answer with an image
		"http://10.0.0.1/a.png",
		"http://192.168.1.1/a.png",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::1]/a.png",
		"http://[fd00::1]/a.png",
	} {
		if _, err := f.Fetch(context.Background(), target); !errors.Is(err, errImageUnreachable) {
			t.Errorf("Fetch(%s) = %v, want %v", target, err, errImageUnreachable)
		}
	}
}

// An allowed host redirecting somewhere private is the standard way around a
// check that only looks at the URL it was given.
func TestFetchImageRefusesARedirectToAPrivateAddress(t *testing.T) {
	var reached atomic.Bool
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
	}))
	defer internal.Close()
	front := httptest.NewServer(http.RedirectHandler(internal.URL+"/secret.png", http.StatusFound))
	defer front.Close()

	f := newImageFetcher(safefetch.Allowing(front.Listener.Addr().String()))
	if _, err := f.Fetch(context.Background(), front.URL+"/a.png"); !errors.Is(err, errImageUnreachable) {
		t.Errorf("err = %v, want %v", err, errImageUnreachable)
	}
	if reached.Load() {
		t.Error("the redirect was followed to the private server")
	}
}

// Over HTTP, through all three endpoints that take an image URL. The answer has
// to be the same whether something listens on the address or not: a difference
// is a port scanner.
func TestImageURLEndpointsDoNotRevealPrivateAddresses(t *testing.T) {
	ts := newTestServer(t)
	cookie := ts.login("alice")
	tripID := ts.createTrip(cookie, "Iceland")

	listening := serveBytes(t, paddedPNG(t, 0))
	closed := httptest.NewServer(http.NotFoundHandler())
	silent := closed.URL + "/cover.png"
	closed.Close()

	endpoints := map[string]func(target string) *httptest.ResponseRecorder{
		"media url": func(target string) *httptest.ResponseRecorder {
			return ts.do(http.MethodPost, "/api/trips/"+tripID+"/media/url", cookie, `{"url":"`+target+`"}`)
		},
		"create location": func(target string) *httptest.ResponseRecorder {
			return ts.createLocationMultipartReq(cookie, tripID, []locationCreatePart{
				{field: "location", value: locationJSON("Pergamon")},
				{field: "image_url", value: target},
			})
		},
		"create trip": func(target string) *httptest.ResponseRecorder {
			return ts.createTripMultipartReq(cookie, []locationCreatePart{
				{field: "trip", value: tripJSON("Nowhere")},
				{field: "image_url", value: target},
			})
		},
	}
	for name, post := range endpoints {
		open, shut := post(listening), post(silent)
		if open.Code != http.StatusBadRequest || shut.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d and %d, want 400 for both", name, open.Code, shut.Code)
		}
		if open.Body.String() != shut.Body.String() {
			t.Errorf("%s: a listening port answers %s and a closed one %s", name, open.Body, shut.Body)
		}
	}
}
