package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrNotFound is returned by Store lookups that find no matching row,
// regardless of dialect (wraps sql.ErrNoRows so errors.Is(err, ErrNotFound) works).
var ErrNotFound = errors.New("not found")

// ErrCommit is wrapped by the error WithTx returns when the commit itself
// fails. The outcome is then unknown: if the connection is lost, or the request
// cancelled, while Postgres is committing, the changes may be in place anyway.
var ErrCommit = errors.New("commit failed")

type CreateUserParams struct {
	ID          string
	Username    string
	DisplayName string
	Email       *string
	IsAdmin     bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type UpdateUserParams struct {
	ID          string
	DisplayName string
	IsAdmin     bool
	UpdatedAt   time.Time
}

type CreateAuthIdentityParams struct {
	ID             string
	UserID         string
	Provider       string
	ProviderUserID string
	PasswordHash   *string
	CreatedAt      time.Time
}

type CreateSessionParams struct {
	ID         string
	UserID     string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	LastSeenAt time.Time
	UserAgent  *string
	IP         *string
}

type CreateTripParams struct {
	ID        string
	OwnerID   string
	Title     string
	StartDate *string
	EndDate   *string
	Subtitle  *string
	Currency  string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// UpdateTripParams has no OwnerID: an editor may update a trip they do not
// own, so the query no longer filters by owner and authorization is entirely
// the caller's (see httpapi.Server.tripRole).
type UpdateTripParams struct {
	ID        string
	Title     string
	StartDate *string
	EndDate   *string
	Subtitle  *string
	Currency  string
	UpdatedAt time.Time
}

type CreateFileParams struct {
	ID          string
	TripID      string
	LocationID  *string
	Filename    string
	StoragePath string
	ContentType *string
	Visibility  FileVisibility
	OwnerUserID *string
	SizeBytes   int64
	UploadedAt  time.Time
	Note        *string
}

type CreateExpenseParams struct {
	ID          string
	TripID      string
	Title       string
	AmountMinor int64
	// Currency is nil for the trip's main currency, which is the common case.
	// Anything else must be a code the trip has configured, which the caller
	// checks: the column cannot express it.
	Currency    *string
	SpentOn     string
	PayerUserID *string
	// LocationID must name a location on the same trip, which the caller checks
	// -- the column has no way to express it, since locations carry their own
	// trip_id.
	LocationID *string
	CreatedAt  time.Time
}

// UpdateExpenseParams keeps TripID where UpdateTripParams dropped its OwnerID:
// here it is not an authorization shortcut but the thing that stops an expense
// id belonging to one trip from being edited through a role held on another.
type UpdateExpenseParams struct {
	ID          string
	TripID      string
	Title       string
	AmountMinor int64
	// Currency, like LocationID below, is edited as a whole: nil means the
	// trip's main currency, not "leave it alone".
	Currency    *string
	SpentOn     string
	PayerUserID *string
	// Absent means "no location", not "leave it alone": an expense is edited as
	// a whole, the way its four original fields already are.
	LocationID *string
}

type CreateChecklistParams struct {
	ID          string
	TripID      string
	Title       string
	SortOrder   int
	CreatedAt   time.Time
	Visibility  ChecklistVisibility
	OwnerUserID *string
}

// CreateTripCurrencyParams adds one additional currency to a trip. Code must
// pass ValidCurrency and must not equal the trip's main currency, both checked
// by the caller: the table can express neither.
type CreateTripCurrencyParams struct {
	TripID    string
	Code      string
	RatePPB   int64
	CreatedAt time.Time
}

// CurrencyUsage is how many expenses on a trip are recorded in one currency,
// which is what the guard against removing a currency still in use reads.
type CurrencyUsage struct {
	Code         string
	ExpenseCount int64
}

type UpsertTripNoteParams struct {
	TripID    string
	Body      string
	UpdatedAt time.Time
	UpdatedBy *string
}

type CreateChecklistItemParams struct {
	ID          string
	ChecklistID string
	Text        string
	Checked     bool
	SortOrder   int
	CreatedAt   time.Time
}

type CreateItineraryEntryParams struct {
	ID             string
	ItineraryDayID string
	LocationID     string
	SortOrder      int
	Note           *string
}

type CreateMediaAssetParams struct {
	ID          string
	TripID      string
	Kind        string // "upload" | "url"
	StoragePath *string
	ExternalURL *string
	ContentType *string
	Width       *int
	Height      *int
	SourceURL   *string
	Credit      *string
	License     *string
	CreatedAt   time.Time
}

type CreateLocationParams struct {
	ID        string
	TripID    string
	Category  string
	Title     string
	Notes     *string
	ShowOnMap bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

type UpdateLocationParams struct {
	ID        string
	TripID    string
	Category  string
	Title     string
	Notes     *string
	ShowOnMap bool
	UpdatedAt time.Time
}

type UpsertLocationGeoParams struct {
	ID         string
	LocationID string
	Lat        *float64
	Lng        *float64
	Address    *string
	OSMType    *string
	OSMID      *string
}

type CreateLocationLinkParams struct {
	ID         string
	LocationID string
	URL        string
	Label      *string
	SortOrder  int
}

// Store is the dialect-agnostic data access interface. internal/db provides
// one implementation per supported database (sqliteStore, postgresStore),
// each wrapping its own sqlc-generated Queries and converting rows into the
// shared domain types in domain.go.
type Store interface {
	CreateUser(ctx context.Context, p CreateUserParams) (User, error)
	GetUserByID(ctx context.Context, id string) (User, error)
	GetUserByUsername(ctx context.Context, username string) (User, error)
	// SearchUsers finds users whose username or display name contains `query`,
	// case-insensitively, capped at limit. Matching is done on a lowercased
	// pattern built here, so callers pass the raw text.
	SearchUsers(ctx context.Context, query string, limit int) ([]UserSummary, error)
	// CountUsers answers one question, asked in two places: is this the first
	// account on the instance? That decides both whether it becomes an admin
	// and whether a closed registration accepts it anyway.
	CountUsers(ctx context.Context) (int64, error)
	// LockUserCreation makes the transaction it runs in the only one that can
	// create a user until it ends, so CountUsers and the insert after it see
	// the same table. Only meaningful inside WithTx, before CountUsers.
	//
	// A no-op on SQLite, where WithTx's BEGIN IMMEDIATE already serialises
	// every writing transaction. Postgres's default READ COMMITTED takes no
	// lock for a read, so without this two simultaneous first registrations
	// both count zero users and both become admins.
	LockUserCreation(ctx context.Context) error
	// ListUsers is the admin screen's list, ordered by username.
	ListUsers(ctx context.Context) ([]UserWithTripCount, error)
	// CountAdmins backs the last-admin guard rails: an instance must never end
	// up with nobody who can administer it.
	CountAdmins(ctx context.Context) (int64, error)
	// UpdateUser changes a user's display name and admin flag. Username is not
	// updatable on purpose — see the query.
	UpdateUser(ctx context.Context, p UpdateUserParams) (User, error)
	// DeleteUser reports whether a user was actually removed. Their trips,
	// sessions, identities and memberships go with them by cascade.
	DeleteUser(ctx context.Context, id string) (bool, error)

	// Instance settings. GetAppSetting returns ErrNotFound for an unset name,
	// so callers decide their own default rather than being handed a zero
	// value that might be a legitimate setting.
	GetAppSetting(ctx context.Context, name string) (string, error)
	SetAppSetting(ctx context.Context, name, value string) error

	CreateAuthIdentity(ctx context.Context, p CreateAuthIdentityParams) (AuthIdentity, error)
	GetAuthIdentityByProvider(ctx context.Context, provider, providerUserID string) (AuthIdentity, error)
	// UpdateAuthIdentityPassword replaces the stored hash for one identity.
	UpdateAuthIdentityPassword(ctx context.Context, provider, providerUserID, passwordHash string) error

	CreateSession(ctx context.Context, p CreateSessionParams) (Session, error)
	GetSessionByID(ctx context.Context, id string) (Session, error)
	TouchSession(ctx context.Context, id string, lastSeenAt, expiresAt time.Time) error
	DeleteSession(ctx context.Context, id string) error
	// DeleteSessionsByUserID logs a user out everywhere, used when their
	// password changes.
	DeleteSessionsByUserID(ctx context.Context, userID string) error
	DeleteExpiredSessions(ctx context.Context, now time.Time) error
	// CountActiveSessions counts the sessions that have not expired by now,
	// for the caravel_sessions_active metric.
	CountActiveSessions(ctx context.Context, now time.Time) (int64, error)

	// InstanceCounts totals the instance's data for the metrics endpoint.
	InstanceCounts(ctx context.Context) (InstanceCounts, error)

	CreateTrip(ctx context.Context, p CreateTripParams) (Trip, error)
	GetTripByID(ctx context.Context, id string) (Trip, error)
	// ListTripsForUser returns every trip the user owns or is a member of,
	// each carrying their role on it and the owner's name.
	ListTripsForUser(ctx context.Context, userID string) ([]TripForUser, error)
	UpdateTrip(ctx context.Context, p UpdateTripParams) (Trip, error)
	// LockTrip makes other transactions that lock the same trip, or that add
	// something to it, wait until this one ends. Only meaningful inside
	// WithTx, and before anything else in it: everything that takes this lock
	// takes it first, so that two transactions cannot wait for each other. A
	// trip that does not exist is not an error.
	//
	// Like LockUserCreation, a no-op on SQLite and needed on Postgres.
	LockTrip(ctx context.Context, id string) error
	// LockAllTrips is LockTrip for every trip there is or could be: until the
	// transaction ends, no trip can be created, changed or deleted, and
	// nothing can be added to one. Reading still works.
	//
	// For deleting a user, who can be referenced from any trip: by files,
	// checklists, memberships, expenses and notes. Locking the right rows would
	// mean keeping a list of all of those, and would still miss a trip that is
	// created meanwhile.
	LockAllTrips(ctx context.Context) error
	// DeleteTrip reports whether a matching (id, ownerID) trip was deleted.
	DeleteTrip(ctx context.Context, id, ownerID string) (bool, error)
	// SetTripPreviewImage sets (or clears, if imageID is nil) a trip's preview
	// image. Not owner-scoped — an editor may change a trip's cover photo.
	SetTripPreviewImage(ctx context.Context, id string, imageID *string, updatedAt time.Time) (Trip, error)

	// Trip membership. The owner is not stored as a member (see migration
	// 0007), so every one of these answers a question about non-owners only.
	// GetTripMember returns ErrNotFound when the user is not a member —
	// including when they are the owner.
	GetTripMember(ctx context.Context, tripID, userID string) (TripMember, error)
	ListTripMembers(ctx context.Context, tripID string) ([]TripMember, error)
	// UpsertTripMember adds a member or changes an existing member's role;
	// role must be Assignable (editor or viewer).
	UpsertTripMember(ctx context.Context, tripID, userID string, role TripRole, createdAt time.Time) (TripMember, error)
	// DeleteTripMember reports whether a membership was actually removed.
	DeleteTripMember(ctx context.Context, tripID, userID string) (bool, error)
	CountTripMembers(ctx context.Context, tripID string) (int64, error)

	CreateLocation(ctx context.Context, p CreateLocationParams) (Location, error)
	GetLocationByID(ctx context.Context, id string) (Location, error)
	// ListLocationsByTrip lists locations for a trip, optionally filtered by
	// category.
	ListLocationsByTrip(ctx context.Context, tripID string, category *string) ([]Location, error)
	UpdateLocation(ctx context.Context, p UpdateLocationParams) (Location, error)
	DeleteLocation(ctx context.Context, id, tripID string) (bool, error)
	// SetLocationImage sets (or clears, if imageID is nil) a location's image.
	SetLocationImage(ctx context.Context, id, tripID string, imageID *string, updatedAt time.Time) (Location, error)

	UpsertLocationGeo(ctx context.Context, p UpsertLocationGeoParams) (LocationGeo, error)
	GetLocationGeoByLocationID(ctx context.Context, locationID string) (LocationGeo, error)

	CreateLocationLink(ctx context.Context, p CreateLocationLinkParams) (LocationLink, error)
	ListLocationLinksByLocation(ctx context.Context, locationID string) ([]LocationLink, error)
	DeleteLocationLink(ctx context.Context, id, locationID string) (bool, error)

	CreateLocationTag(ctx context.Context, locationID, tag string) error
	ListLocationTagsByLocation(ctx context.Context, locationID string) ([]string, error)
	// ListLocationTagsByTrip returns every tag on the trip with the location it
	// is on, so the locations list can attach tags in one query rather than one
	// per row. Deduplicated, it is also the trip vocabulary the editor
	// suggests.
	ListLocationTagsByTrip(ctx context.Context, tripID string) ([]LocationTag, error)
	// DeleteLocationTagsByLocation clears a location's tags. The set is
	// replaced as a whole, so a write is this followed by CreateLocationTag per
	// tag, inside one transaction.
	DeleteLocationTagsByLocation(ctx context.Context, locationID string) error

	CreateMediaAsset(ctx context.Context, p CreateMediaAssetParams) (MediaAsset, error)
	GetMediaAssetByID(ctx context.Context, id string) (MediaAsset, error)
	// DeleteUnusedMediaAsset removes an image that no location and no trip
	// cover refers to, and returns its blob keys: none if it is still in use
	// or has no stored file.
	DeleteUnusedMediaAsset(ctx context.Context, id string) ([]string, error)

	// ListMapLocations returns locations with coordinates and show_on_map=true.
	ListMapLocations(ctx context.Context, tripID string) ([]MapLocation, error)

	// ListLocationCoordinates returns every location on the trip that has
	// coordinates, regardless of show_on_map — see LocationCoordinate for why
	// that differs from ListMapLocations.
	ListLocationCoordinates(ctx context.Context, tripID string) ([]LocationCoordinate, error)

	// UpsertItineraryDayNotes creates the day row if needed (this is the only
	// way itinerary_days rows come into existence — see plan Section 5) and
	// sets its notes. newID is used only if a new row must be inserted.
	UpsertItineraryDayNotes(ctx context.Context, newID, tripID, date string, notes *string) (ItineraryDay, error)
	// EnsureItineraryDay returns the day for (tripID, date), creating it with
	// no notes if it does not exist yet. It differs from
	// UpsertItineraryDayNotes in the one way that matters to a caller who only
	// wants the row to exist: passing nil notes to the upsert *clears* the
	// notes of a day that already has them, which is right for "set the notes
	// to nothing" and wrong for "make sure this day is there". newID is used
	// only if a row must be inserted.
	//
	// Two callers racing to create the same day both get the one row: the
	// insert skips a day that already exists instead of failing on the
	// (trip_id, date) unique constraint, and the row is read back afterwards.
	EnsureItineraryDay(ctx context.Context, newID, tripID, date string) (ItineraryDay, error)
	ListItineraryDaysByTrip(ctx context.Context, tripID string) ([]ItineraryDay, error)
	GetItineraryDayByID(ctx context.Context, id string) (ItineraryDay, error)
	// DeleteItineraryDay removes the day and, through the entries table's
	// ON DELETE CASCADE, everything planned on it. Reports false if no row
	// matched both id and tripID.
	DeleteItineraryDay(ctx context.Context, id, tripID string) (bool, error)

	CreateItineraryEntry(ctx context.Context, p CreateItineraryEntryParams) (ItineraryEntry, error)
	ListItineraryEntriesByTrip(ctx context.Context, tripID string) ([]ItineraryEntryDetail, error)
	// ListItineraryEntriesByDay returns one day's entries in stored order. Used
	// to number a new entry, and to check a reorder against the entries the day
	// actually has.
	ListItineraryEntriesByDay(ctx context.Context, itineraryDayID string) ([]ItineraryEntry, error)
	// SetItineraryEntrySortOrder reports whether it matched a row, so a reorder
	// naming an entry from another day fails rather than silently doing nothing.
	SetItineraryEntrySortOrder(ctx context.Context, id, itineraryDayID string, sortOrder int) (bool, error)
	// SetItineraryEntryDay moves an entry to another day, giving it a position
	// there at the same time. fromDayID is the day the entry is expected to be
	// on: reporting false rather than moving something unexpected is what makes
	// a move safe to run against a client that read the itinerary a moment ago.
	SetItineraryEntryDay(ctx context.Context, id, fromDayID, toDayID string, sortOrder int) (bool, error)
	DeleteItineraryEntry(ctx context.Context, id, itineraryDayID string) (bool, error)
	// ListItineraryDatesByLocation returns every day one location appears on,
	// ordered by date. The read side of a location's dates and the starting
	// point of the reconcile that writes them, so both agree by construction.
	// Duplicates for one date are possible and are returned as they are.
	ListItineraryDatesByLocation(ctx context.Context, locationID string) ([]LocationItineraryDate, error)
	// ListLocationDatesByTrip is the trip-wide version, for the locations list.
	// Bucket the rows by location in Go; calling the by-location query per card
	// is a query per location.
	ListLocationDatesByTrip(ctx context.Context, tripID string) ([]LocationItineraryDate, error)

	CreateFile(ctx context.Context, p CreateFileParams) (File, error)
	GetFileByID(ctx context.Context, id string) (File, error)
	// ListTripFiles returns every file on the trip — both trip-level ones and
	// those attached to one of its locations — newest first, each carrying the
	// title of the location it belongs to (nil for trip-level). It used to
	// filter item_id IS NULL (location_id since migration 0013), which hid
	// location-attached files from the trip's Files tab even though they are
	// files on that trip. ListTripFiles and ListLocationFiles both take the
	// *reading* user, because a personal file belongs to whoever uploaded it
	// and must not appear in anyone else's list.
	ListTripFiles(ctx context.Context, tripID, userID string) ([]FileDetail, error)
	ListLocationFiles(ctx context.Context, locationID, userID string) ([]File, error)
	// UpdateFileNote replaces a file's note, or clears it when note is nil —
	// the one field a file has that can change after upload. Scoped by trip
	// like DeleteFile; returns ErrNotFound if no row matches both.
	UpdateFileNote(ctx context.Context, id, tripID string, note *string) (File, error)
	// SetFileVisibility is separate from UpdateFileNote because the two carry
	// different authorization rules: an editor may retitle shared content, but
	// only the uploader may make their own file personal or public.
	SetFileVisibility(ctx context.Context, id, tripID string, visibility FileVisibility) (File, error)
	// ListPersonalFilesForUser finds the rows to remove when someone stops
	// being a member of a trip. Returned rather than deleted in one statement
	// so the caller can delete each blob too.
	ListPersonalFilesForUser(ctx context.Context, tripID, userID string) ([]File, error)
	DeleteFile(ctx context.Context, id, tripID string) (bool, error)
	// The List…StoragePaths methods return the blob keys of everything that
	// deleting a trip, a location or a user's trips removes by cascade. Call
	// them before the delete and inside the same WithTx: afterwards nothing
	// records where the bytes are.
	ListTripStoragePaths(ctx context.Context, tripID string) ([]string, error)
	ListLocationStoragePaths(ctx context.Context, locationID string) ([]string, error)
	ListOwnedTripsStoragePaths(ctx context.Context, ownerID string) ([]string, error)
	// DeletePersonalFilesByUser removes a user's personal files on every trip
	// and returns their blob keys, for when the account itself is deleted.
	DeletePersonalFilesByUser(ctx context.Context, userID string) ([]string, error)

	CreateChecklist(ctx context.Context, p CreateChecklistParams) (Checklist, error)
	GetChecklistByID(ctx context.Context, id string) (Checklist, error)
	// ListChecklistsByTrip takes the reading user: a personal list belongs to
	// whoever created it and must not appear in anyone else's list.
	ListChecklistsByTrip(ctx context.Context, tripID, userID string) ([]Checklist, error)
	// SetChecklistVisibility is author-only; UpdateChecklistTitle follows the
	// list's own write rule (see httpapi.canModifyChecklist).
	SetChecklistVisibility(ctx context.Context, id, tripID string, visibility ChecklistVisibility) (Checklist, error)
	UpdateChecklistTitle(ctx context.Context, id, tripID, title string) (Checklist, error)
	// ListPersonalChecklistsForUser finds what to remove when someone stops
	// being a member of a trip.
	ListPersonalChecklistsForUser(ctx context.Context, tripID, userID string) ([]Checklist, error)
	DeleteChecklist(ctx context.Context, id, tripID string) (bool, error)
	// DeletePersonalChecklistsByUser removes a user's personal lists on every
	// trip, for when the account itself is deleted.
	DeletePersonalChecklistsByUser(ctx context.Context, userID string) error

	CreateChecklistItem(ctx context.Context, p CreateChecklistItemParams) (ChecklistItem, error)
	ListChecklistItemsByChecklist(ctx context.Context, checklistID string) ([]ChecklistItem, error)
	SetChecklistItemChecked(ctx context.Context, id, checklistID string, checked bool) (ChecklistItem, error)
	UpdateChecklistItemText(ctx context.Context, id, checklistID, text string) (ChecklistItem, error)
	DeleteChecklistItem(ctx context.Context, id, checklistID string) (bool, error)

	// The trip notepad: one markdown document per trip.
	//
	// GetTripNote returns ErrNotFound for a trip nobody has written on, which
	// the handler turns into an empty body rather than a 404 — see
	// httpapi.handleGetTripNote for why the client is given one shape.
	GetTripNote(ctx context.Context, tripID string) (TripNote, error)
	// UpsertTripNote writes the note, creating the row on first save. Last
	// write wins: it takes no expected version, matching how itinerary day
	// notes already behave.
	UpsertTripNote(ctx context.Context, p UpsertTripNoteParams) (TripNote, error)
	// DeleteTripNote is how a cleared note goes away, so that "no note" has a
	// single representation. Reports whether a row was actually removed.
	DeleteTripNote(ctx context.Context, tripID string) (bool, error)

	// Trip currencies: the extra codes a trip may record expenses in, each
	// with its rate into the trip's main currency.
	//
	// The set is replaced wholesale rather than patched, the same shape as the
	// expense shares below: callers run DeleteTripCurrenciesByTrip and then
	// CreateTripCurrency inside one WithTx, so two people saving the rates
	// produce one set or the other and never a mixture.
	ListTripCurrencies(ctx context.Context, tripID string) ([]TripCurrency, error)
	CreateTripCurrency(ctx context.Context, p CreateTripCurrencyParams) (TripCurrency, error)
	DeleteTripCurrenciesByTrip(ctx context.Context, tripID string) error
	// CountExpensesByCurrency reports, per non-nil currency, how many expenses
	// on the trip hold it. Currencies with no expenses are simply absent.
	CountExpensesByCurrency(ctx context.Context, tripID string) ([]CurrencyUsage, error)

	// Expenses. No reading user is threaded through any of these, unlike the
	// file and checklist listings: every expense on a trip is visible to
	// everyone on it, so there is nothing per-reader to filter.
	CreateExpense(ctx context.Context, p CreateExpenseParams) (Expense, error)
	GetExpenseByID(ctx context.Context, id string) (Expense, error)
	ListExpensesByTrip(ctx context.Context, tripID string) ([]Expense, error)
	UpdateExpense(ctx context.Context, p UpdateExpenseParams) (Expense, error)
	// DeleteExpense reports whether a matching (id, tripID) expense was deleted.
	DeleteExpense(ctx context.Context, id, tripID string) (bool, error)

	// Expense shares: who an expense was for. An expense with no shares is
	// for everyone on the trip, resolved by the caller rather than stored --
	// see migration 0012.
	//
	// The set is replaced wholesale rather than patched, so callers run
	// DeleteExpenseSharesByExpense and then CreateExpenseShare inside one
	// WithTx.
	CreateExpenseShare(ctx context.Context, expenseID, userID string) error
	DeleteExpenseSharesByExpense(ctx context.Context, expenseID string) error
	// ListExpenseShareUsers returns the user ids sharing one expense, sorted.
	ListExpenseShareUsers(ctx context.Context, expenseID string) ([]string, error)
	// ListExpenseSharesByTrip returns every share on a trip, so a listing
	// costs one query rather than one per expense.
	ListExpenseSharesByTrip(ctx context.Context, tripID string) ([]ExpenseShare, error)

	// WithTx runs fn with a Store bound to a single transaction, committing
	// on success and rolling back if fn returns an error.
	//
	// An error that wraps ErrCommit came from the commit. Any other error means
	// that nothing was written.
	WithTx(ctx context.Context, fn func(Store) error) error
}

// likeContains builds the LIKE pattern for a case-insensitive "contains"
// search. Lowercased to match the LOWER() on the column side.
//
// LIKE's own wildcards are *not* escaped: see the note on SearchUsers in
// queries/users.sql — sqlc's sqlite grammar rejects the ESCAPE clause that
// would make escaping mean the same thing in both dialects, and escaping
// without it would work in one and silently not in the other. So a typed % or
// _ behaves as a wildcard here, which for a search box is a feature at worst.
func likeContains(query string) string {
	return "%" + strings.ToLower(query) + "%"
}

// NewStore builds the Store implementation for the given driver, wrapping an
// already-open, already-migrated *sql.DB (see db.Open).
func NewStore(driver string, conn *sql.DB) (Store, error) {
	switch driver {
	case "sqlite":
		return newSQLiteStore(conn), nil
	case "postgres":
		return newPostgresStore(conn), nil
	default:
		return nil, fmt.Errorf("unknown db driver %q", driver)
	}
}

func strPtr(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	v := ns.String
	return &v
}

func nullString(p *string) sql.NullString {
	if p == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *p, Valid: true}
}

func floatPtr(nf sql.NullFloat64) *float64 {
	if !nf.Valid {
		return nil
	}
	v := nf.Float64
	return &v
}

func nullFloat64(p *float64) sql.NullFloat64 {
	if p == nil {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *p, Valid: true}
}

func intPtr64(ni sql.NullInt64) *int {
	if !ni.Valid {
		return nil
	}
	v := int(ni.Int64)
	return &v
}

func nullInt64(p *int) sql.NullInt64 {
	if p == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(*p), Valid: true}
}

func intPtr32(ni sql.NullInt32) *int {
	if !ni.Valid {
		return nil
	}
	v := int(ni.Int32)
	return &v
}

func nullInt32(p *int) sql.NullInt32 {
	if p == nil {
		return sql.NullInt32{}
	}
	return sql.NullInt32{Int32: int32(*p), Valid: true}
}
