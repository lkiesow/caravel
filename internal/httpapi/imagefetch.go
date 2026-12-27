package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"

	"caravel/internal/buildinfo"
	"caravel/internal/imaging"
	"caravel/internal/safefetch"
)

// imageFetchMaxRedirects matches what http.DefaultClient allows. Image hosts
// redirect more than pages do (a CDN in front of a CDN), so this is higher
// than safefetch's default.
const imageFetchMaxRedirects = 10

// errImageUnreachable is what a caller learns when a request did not get an
// answer, whatever the reason. "Refused by the guard", "no such name" and
// "nothing listens on that port" are deliberately one message: told apart, they
// let anyone who may add an image map the network this server runs in. The
// actual reason goes to the log.
var errImageUnreachable = errors.New("the address could not be reached or is not allowed")

// imageFetcher downloads images from URLs the app did not choose.
//
// The URL is typed by a user or comes from a web page the assistant read, so
// where it may lead is safefetch's decision. The size limit, the timeout and
// the User-Agent are this type's own business.
type imageFetcher struct {
	policy safefetch.Policy
	client *http.Client
}

func newImageFetcher(policy safefetch.Policy) *imageFetcher {
	return &imageFetcher{
		policy: policy,
		client: policy.Client(safefetch.Options{
			Timeout:      imageFetchTimeout,
			MaxRedirects: imageFetchMaxRedirects,
		}),
	}
}

// Fetch downloads rawURL (bounded by imageFetchTimeout and
// maxImageUploadBytes, same limits as a direct upload) and decodes/resizes
// it exactly like an uploaded file, so a pasted-URL image ends up stored
// and served identically to one the user uploaded directly.
//
// Its errors are shown to the user.
func (f *imageFetcher) Fetch(ctx context.Context, rawURL string) (imaging.Result, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, imageFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return imaging.Result{}, err
	}
	// Identify ourselves, the same way internal/geocode and internal/wikimedia
	// do. Not politeness: Wikimedia answers the default Go User-Agent with
	// 403, so without this every cover the assistant found on Wikipedia failed
	// to download while the same URL opened fine in a browser.
	req.Header.Set("User-Agent", "Caravel/"+buildinfo.Version+" (self-hosted trip planner)")

	if err := f.policy.Guard(req.URL); err != nil {
		return imaging.Result{}, unreachable(req.URL, err)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return imaging.Result{}, unreachable(req.URL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return imaging.Result{}, fmt.Errorf("server returned status %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageUploadBytes+1))
	if err != nil {
		return imaging.Result{}, unreachable(req.URL, err)
	}
	if len(data) > maxImageUploadBytes {
		return imaging.Result{}, fmt.Errorf("image exceeds maximum size of %d bytes", maxImageUploadBytes)
	}

	return imaging.DecodeAndResizeBytes(data)
}

// unreachable logs why a fetch failed and returns the error that does not say.
//
// Only the host is logged. The rest of a pasted URL can carry a signature or a
// token, and *url.Error repeats the whole URL, so it is unwrapped first.
func unreachable(u *url.URL, err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	slog.Warn("image fetch failed", "host", u.Host, "err", err)
	return errImageUnreachable
}
