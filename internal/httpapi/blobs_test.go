package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"caravel/internal/db"
	"caravel/internal/storagefs"
)

// Deleting a trip, a location or an account removes rows by cascade, which
// takes the only record of where the stored bytes are. These tests look at the
// blob store itself: the API answers 404 for a deleted file either way.

func (ts *testServer) fileKey(id string) string {
	ts.t.Helper()
	file, err := ts.Store.GetFileByID(context.Background(), id)
	if err != nil {
		ts.t.Fatalf("look up file: %v", err)
	}
	return file.StoragePath
}

func (ts *testServer) mediaKey(id string) string {
	ts.t.Helper()
	asset, err := ts.Store.GetMediaAssetByID(context.Background(), id)
	if err != nil {
		ts.t.Fatalf("look up media asset: %v", err)
	}
	return *asset.StoragePath
}

func (ts *testServer) assertStored(what, key string, want bool) {
	ts.t.Helper()
	f, err := ts.Blob.Open(context.Background(), key)
	if err == nil {
		f.Close()
	}
	if got := err == nil; got != want {
		ts.t.Errorf("%s: stored is %v, want %v (open: %v)", what, got, want, err)
	}
}

func (ts *testServer) mustUpload(path string, as *http.Cookie, name, contentType string, content []byte, visibility string) string {
	ts.t.Helper()
	w := ts.uploadWithFields(path, as, name, contentType, content, map[string]string{"visibility": visibility})
	if w.Code != http.StatusCreated {
		ts.t.Fatalf("upload %s: got %d, body %s", name, w.Code, w.Body.String())
	}
	return decode[map[string]any](ts.t, w)["id"].(string)
}

func (ts *testServer) mustDelete(path string, as *http.Cookie) {
	ts.t.Helper()
	if w := ts.do(http.MethodDelete, path, as, ""); w.Code != http.StatusNoContent {
		ts.t.Fatalf("DELETE %s: got %d, body %s", path, w.Code, w.Body.String())
	}
}

func TestDeletingTripDeletesItsStoredFiles(t *testing.T) {
	f := setupRole(t, db.RoleEditor)
	ts := f.ts

	gone := map[string]string{
		"trip file": ts.fileKey(f.fileID),
		"image":     ts.mediaKey(f.mediaID),
		"another member's personal file": ts.fileKey(
			f.uploadFile(t, f.actor, "passport.txt", "personal")),
		"location file": ts.fileKey(ts.mustUpload("/api/locations/"+f.locationID+"/files",
			f.owner, "ticket.txt", "text/plain", []byte("x"), "trip")),
	}
	otherTrip := ts.createTrip(f.owner, "Other trip")
	otherFile := ts.fileKey(ts.mustUpload("/api/trips/"+otherTrip+"/files",
		f.owner, "keep.txt", "text/plain", []byte("x"), "trip"))
	otherImage := ts.mediaKey(ts.mustUpload("/api/trips/"+otherTrip+"/media",
		f.owner, "keep.png", "image/png", onePixelPNG, ""))
	for what, key := range gone {
		ts.assertStored(what+" before the delete", key, true)
	}

	ts.mustDelete("/api/trips/"+f.tripID, f.owner)

	for what, key := range gone {
		ts.assertStored(what, key, false)
	}
	ts.assertStored("file of another trip", otherFile, true)
	ts.assertStored("image of another trip", otherImage, true)
}

type failingDeleteStore struct{ db.Store }

func (f failingDeleteStore) WithTx(ctx context.Context, fn func(db.Store) error) error {
	return f.Store.WithTx(ctx, func(tx db.Store) error { return fn(failingDeleteStore{tx}) })
}

func (f failingDeleteStore) DeleteTrip(context.Context, string, string) (bool, error) {
	return false, errors.New("injected DeleteTrip failure")
}

func TestFailedTripDeleteKeepsStoredFiles(t *testing.T) {
	ts := newTestServerWithStore(t, func(s db.Store) db.Store { return failingDeleteStore{s} })
	owner := ts.login("owner")
	tripID := ts.createTrip(owner, "Trip")
	key := ts.fileKey(ts.mustUpload("/api/trips/"+tripID+"/files",
		owner, "keep.txt", "text/plain", []byte("x"), "trip"))

	if w := ts.do(http.MethodDelete, "/api/trips/"+tripID, owner, ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("delete trip: got %d, want 500", w.Code)
	}
	ts.assertStored("file of a trip that still exists", key, true)
}

func TestDeletingLocationDeletesItsStoredFiles(t *testing.T) {
	f := setupRole(t, db.RoleEditor)
	ts := f.ts

	files := "/api/locations/" + f.locationID + "/files"
	shared := ts.fileKey(ts.mustUpload(files, f.owner, "ticket.txt", "text/plain", []byte("x"), "trip"))
	personal := ts.fileKey(ts.mustUpload(files, f.actor, "passport.txt", "text/plain", []byte("x"), "personal"))
	tripFile := ts.fileKey(f.fileID)

	ts.mustDelete("/api/locations/"+f.locationID, f.owner)

	ts.assertStored("location file", shared, false)
	ts.assertStored("another member's personal location file", personal, false)
	ts.assertStored("trip-level file", tripFile, true)
}

func TestDeletingLocationDeletesItsImageOnlyWhenUnused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		share func(ts *testServer, f *roleFixture, body string)
		want  bool
	}{
		{"unused elsewhere", func(*testServer, *roleFixture, string) {}, false},
		{"used by another location", func(ts *testServer, f *roleFixture, body string) {
			other := ts.createLocation(f.owner, f.tripID, "Other")
			if w := ts.do(http.MethodPut, "/api/locations/"+other+"/image", f.owner, body); w.Code != http.StatusOK {
				ts.t.Fatalf("set other image: got %d", w.Code)
			}
		}, true},
		{"used as the trip cover", func(ts *testServer, f *roleFixture, body string) {
			if w := ts.do(http.MethodPut, "/api/trips/"+f.tripID+"/preview-image", f.owner, body); w.Code != http.StatusOK {
				ts.t.Fatalf("set trip cover: got %d", w.Code)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupRole(t, db.RoleOwner)
			ts := f.ts
			key := ts.mediaKey(f.mediaID)
			body := `{"media_asset_id":"` + f.mediaID + `"}`
			if w := ts.do(http.MethodPut, "/api/locations/"+f.locationID+"/image", f.owner, body); w.Code != http.StatusOK {
				t.Fatalf("set image: got %d, body %s", w.Code, w.Body.String())
			}
			tc.share(ts, f, body)

			ts.mustDelete("/api/locations/"+f.locationID, f.owner)

			ts.assertStored("image", key, tc.want)
			_, err := ts.Store.GetMediaAssetByID(context.Background(), f.mediaID)
			if got := !errors.Is(err, db.ErrNotFound); got != tc.want {
				t.Errorf("media row exists is %v, want %v (err %v)", got, tc.want, err)
			}
		})
	}
}

func TestDeletingUserDeletesTheirStoredFiles(t *testing.T) {
	// The owner registered first, which makes them the admin.
	f := setupRole(t, db.RoleEditor)
	ts := f.ts
	ctx := context.Background()

	ownTrip := ts.createTrip(f.actor, "Actor's trip")
	ownFile := ts.fileKey(ts.mustUpload("/api/trips/"+ownTrip+"/files",
		f.actor, "own.txt", "text/plain", []byte("x"), "trip"))
	ownImage := ts.mediaKey(ts.mustUpload("/api/trips/"+ownTrip+"/media",
		f.actor, "own.png", "image/png", onePixelPNG, ""))

	// And on somebody else's trip.
	personalID := f.uploadFile(t, f.actor, "passport.txt", "personal")
	personal := ts.fileKey(personalID)
	shared := ts.fileKey(f.uploadFile(t, f.actor, "booking.txt", "trip"))
	ownersPersonal := ts.fileKey(f.uploadFile(t, f.owner, "owner-passport.txt", "personal"))
	lists := "/api/trips/" + f.tripID + "/checklists"
	personalList := ts.mustCreate(http.MethodPost, lists, f.actor,
		`{"title":"Private","visibility":"personal"}`, http.StatusCreated)
	sharedList := ts.mustCreate(http.MethodPost, lists, f.actor,
		`{"title":"Shared","visibility":"shared"}`, http.StatusCreated)

	actor, err := ts.Store.GetUserByUsername(ctx, "actor")
	if err != nil {
		t.Fatalf("look up actor: %v", err)
	}
	ts.mustDelete("/api/admin/users/"+actor.ID, f.owner)

	ts.assertStored("file on their own trip", ownFile, false)
	ts.assertStored("image on their own trip", ownImage, false)
	ts.assertStored("their personal file on another trip", personal, false)
	ts.assertStored("the file they shared with another trip", shared, true)
	ts.assertStored("the other owner's personal file", ownersPersonal, true)
	if _, err := ts.Store.GetFileByID(ctx, personalID); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("row of their personal file: got %v, want ErrNotFound", err)
	}
	if _, err := ts.Store.GetChecklistByID(ctx, personalList); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("their personal checklist: got %v, want ErrNotFound", err)
	}
	if _, err := ts.Store.GetChecklistByID(ctx, sharedList); err != nil {
		t.Errorf("the checklist they shared: %v", err)
	}
}

// hookBlob records the keys it stores and runs a hook after each one, which is
// the moment between storing an upload and saving its row.
type hookBlob struct {
	storagefs.Blob
	keys  []string
	onPut func()
}

func (b *hookBlob) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	n, err := b.Blob.Put(ctx, key, r)
	b.keys = append(b.keys, key)
	if b.onPut != nil {
		b.onPut()
	}
	return n, err
}

// An upload can take minutes, and the trip can be deleted meanwhile. The delete
// cannot know about the file yet, so the upload has to remove it.
func TestUploadToDeletedParentLeavesNoFile(t *testing.T) {
	for _, tc := range []struct {
		name, path, delete, contentType string
		content                         []byte
	}{
		{"trip file", "/api/trips/{trip}/files", "/api/trips/{trip}", "text/plain", []byte("x")},
		{"location file", "/api/locations/{location}/files", "/api/locations/{location}", "text/plain", []byte("x")},
		{"image", "/api/trips/{trip}/media", "/api/trips/{trip}", "image/png", onePixelPNG},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupRole(t, db.RoleOwner)
			fill := strings.NewReplacer("{trip}", f.tripID, "{location}", f.locationID).Replace
			blob := &hookBlob{Blob: f.ts.Blob, onPut: func() { f.ts.mustDelete(fill(tc.delete), f.owner) }}
			f.ts.Blob = blob

			w := f.ts.upload(fill(tc.path), f.owner, "late.bin", tc.contentType, tc.content)
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("upload: got %d, want 500, body %s", w.Code, w.Body.String())
			}
			if len(blob.keys) != 1 {
				t.Fatalf("stored %v, want one file", blob.keys)
			}
			f.ts.assertStored("upload to something deleted", blob.keys[0], false)
		})
	}
}

func TestFailedLocationCreateLeavesNoFiles(t *testing.T) {
	ts := newTestServerWithStore(t, func(s db.Store) db.Store {
		return failingStore{Store: s, failCreateFile: true}
	})
	owner := ts.login("owner")
	tripID := ts.createTrip(owner, "Trip")
	blob := &hookBlob{Blob: ts.Blob}
	ts.Blob = blob

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("location", `{"title":"Hut","category":"site"}`); err != nil {
		t.Fatal(err)
	}
	for _, part := range []struct {
		field, name string
		content     []byte
	}{{"image", "a.png", onePixelPNG}, {"file", "b.txt", []byte("x")}} {
		p, err := mw.CreateFormFile(part.field, part.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Write(part.content); err != nil {
			t.Fatal(err)
		}
	}
	mw.Close()
	r := httptest.NewRequest(http.MethodPost, "/api/trips/"+tripID+"/locations", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.AddCookie(owner)
	w := httptest.NewRecorder()
	ts.ServeHTTP(w, r)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("create: got %d, want 500, body %s", w.Code, w.Body.String())
	}
	if len(blob.keys) != 2 {
		t.Fatalf("stored %v, want an image and a file", blob.keys)
	}
	for _, key := range blob.keys {
		ts.assertStored(key, key, false)
	}
}

// beforeTxStore runs a hook once, just before the next transaction: after a
// handler has loaded what it works on, and before it takes the lock.
type beforeTxStore struct {
	db.Store
	hook func(db.Store)
}

func (s *beforeTxStore) WithTx(ctx context.Context, fn func(db.Store) error) error {
	if hook := s.hook; hook != nil {
		s.hook = nil
		hook(s.Store)
	}
	return s.Store.WithTx(ctx, fn)
}

func TestDeletingLocationUsesItsCurrentImage(t *testing.T) {
	f := setupRole(t, db.RoleOwner)
	ts := f.ts
	key := ts.mediaKey(f.mediaID)
	ts.Store = &beforeTxStore{Store: ts.Store, hook: func(s db.Store) {
		if _, err := s.SetLocationImage(context.Background(), f.locationID, f.tripID, &f.mediaID, time.Now().UTC()); err != nil {
			t.Fatalf("set image: %v", err)
		}
	}}

	ts.mustDelete("/api/locations/"+f.locationID, f.owner)
	ts.assertStored("image set just before the delete", key, false)
}

func TestImageDeletedMeanwhileIsNotAttached(t *testing.T) {
	f := setupRole(t, db.RoleOwner)
	ts := f.ts
	ts.Store = &beforeTxStore{Store: ts.Store, hook: func(s db.Store) {
		if _, err := s.DeleteUnusedMediaAsset(context.Background(), f.mediaID); err != nil {
			t.Fatalf("delete image: %v", err)
		}
	}}

	w := ts.do(http.MethodPut, "/api/trips/"+f.tripID+"/preview-image", f.owner, `{"media_asset_id":"`+f.mediaID+`"}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("set cover: got %d, want 400, body %s", w.Code, w.Body.String())
	}
	trip, err := ts.Store.GetTripByID(context.Background(), f.tripID)
	if err != nil {
		t.Fatalf("load trip: %v", err)
	}
	if trip.PreviewImageID != nil {
		t.Errorf("the trip cover points at a deleted image: %s", *trip.PreviewImageID)
	}
}

// lostCommitStore commits and then reports a failure, as Postgres does when the
// connection is lost, or the client gives up, before the commit is confirmed.
type lostCommitStore struct{ db.Store }

func (s lostCommitStore) WithTx(ctx context.Context, fn func(db.Store) error) error {
	if err := s.Store.WithTx(ctx, fn); err != nil {
		return err
	}
	return fmt.Errorf("%w: connection lost", db.ErrCommit)
}

func TestUploadKeepsFileWhenCommitOutcomeIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name, path, contentType string
		content                 []byte
	}{
		{"file", "/files", "text/plain", []byte("x")},
		{"image", "/media", "image/png", onePixelPNG},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupRole(t, db.RoleOwner)
			blob := &hookBlob{Blob: f.ts.Blob}
			f.ts.Blob = blob
			f.ts.Store = lostCommitStore{f.ts.Store}

			w := f.ts.upload("/api/trips/"+f.tripID+tc.path, f.owner, "keep.bin", tc.contentType, tc.content)
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("upload: got %d, want 500, body %s", w.Code, w.Body.String())
			}
			if len(blob.keys) != 1 {
				t.Fatalf("stored %v, want one file", blob.keys)
			}
			f.ts.assertStored("file whose row was committed", blob.keys[0], true)
		})
	}
}

func TestTripCreateKeepsCoverWhenCommitOutcomeIsUnknown(t *testing.T) {
	ts := newTestServer(t)
	owner := ts.login("owner")
	blob := &hookBlob{Blob: ts.Blob}
	ts.Blob = blob
	ts.Store = lostCommitStore{ts.Store}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("trip", `{"title":"Trip"}`); err != nil {
		t.Fatal(err)
	}
	p, err := mw.CreateFormFile("image", "a.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Write(onePixelPNG); err != nil {
		t.Fatal(err)
	}
	mw.Close()
	r := httptest.NewRequest(http.MethodPost, "/api/trips", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.AddCookie(owner)
	w := httptest.NewRecorder()
	ts.ServeHTTP(w, r)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("create: got %d, want 500, body %s", w.Code, w.Body.String())
	}
	if len(blob.keys) != 1 {
		t.Fatalf("stored %v, want one image", blob.keys)
	}
	ts.assertStored("cover whose row was committed", blob.keys[0], true)
}

// afterUpdateStore runs a hook once, inside the transaction that updates a
// location, right after the update itself.
type afterUpdateStore struct {
	db.Store
	hook *func()
}

func (s afterUpdateStore) WithTx(ctx context.Context, fn func(db.Store) error) error {
	return s.Store.WithTx(ctx, func(tx db.Store) error { return fn(afterUpdateStore{tx, s.hook}) })
}

func (s afterUpdateStore) UpdateLocation(ctx context.Context, p db.UpdateLocationParams) (db.Location, error) {
	location, err := s.Store.UpdateLocation(ctx, p)
	if hook := *s.hook; hook != nil {
		*s.hook = nil
		hook()
	}
	return location, err
}

// Saving a location with a new date locks the location and then needs the trip,
// for the new itinerary day. The other requests here lock the trip and then
// need the location. On Postgres that is a deadlock, and one of the two fails,
// unless the update asks for the trip first as well.
func TestUpdatingLocationDatesDoesNotDeadlock(t *testing.T) {
	for _, tc := range []struct{ name, method, path, body string }{
		{"setting its image", http.MethodPut, "/api/locations/{location}/image", `{"media_asset_id":"{media}"}`},
		{"deleting it", http.MethodDelete, "/api/locations/{location}", ""},
		{"deleting its trip", http.MethodDelete, "/api/trips/{trip}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupRole(t, db.RoleOwner)
			fill := strings.NewReplacer("{location}", f.locationID, "{trip}", f.tripID, "{media}", f.mediaID).Replace

			other := make(chan *httptest.ResponseRecorder, 1)
			hook := func() {
				go func() { other <- f.ts.do(tc.method, fill(tc.path), f.owner, fill(tc.body)) }()
				// Long enough for the other request to take its first lock.
				time.Sleep(300 * time.Millisecond)
			}
			f.ts.Store = afterUpdateStore{f.ts.Store, &hook}

			w := f.ts.do(http.MethodPatch, "/api/locations/"+f.locationID, f.owner,
				`{"title":"Hut","category":"site","dates":[{"start_date":"2026-10-03"}]}`)
			if w.Code != http.StatusOK {
				t.Errorf("update location: got %d, body %s", w.Code, w.Body.String())
			}
			if hook != nil {
				t.Fatal("the update never reached the store")
			}
			if w := <-other; w.Code >= 300 {
				t.Errorf("%s: got %d, body %s", tc.name, w.Code, w.Body.String())
			}
		})
	}
}
