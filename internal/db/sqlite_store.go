package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	sqlitegen "caravel/internal/db/sqlc/sqlite/gen"
)

// timeLayout is used to store timestamps as sortable, unambiguous TEXT in
// SQLite.
//
// Fixed-width on purpose, and that is the whole point of not using
// time.RFC3339Nano here: RFC3339Nano trims trailing zeros from the fractional
// part, so ".1Z" and ".12Z" are both valid renderings of timestamps one is
// ahead of -- and as text ".1Z" sorts after ".12Z", because "Z" is greater
// than "2". Every ORDER BY created_at in this dialect is a text comparison, so
// that made rows written inside the same second come back in an order that was
// simply wrong. Nine digits, always, compare correctly.
//
// Rows written before migration 0012 are still in the trimmed layout. They
// parse fine -- see readTimeLayout -- and only compare wrongly against another
// row in the same second, which is why they were left alone rather than
// rewritten.
const timeLayout = "2006-01-02T15:04:05.000000000Z07:00"

// readTimeLayout parses what is stored. Separate from the write layout because
// it has to accept both: the trimmed values written before the layout above,
// and values with no fractional part at all. time.RFC3339Nano is tolerant of
// any number of fractional digits on the way in, including none.
const readTimeLayout = time.RFC3339Nano

type sqliteStore struct {
	q  *sqlitegen.Queries
	db sqlitegen.DBTX
}

func newSQLiteStore(conn *sql.DB) *sqliteStore {
	return &sqliteStore{q: sqlitegen.New(conn), db: conn}
}

func formatTime(t time.Time) string {
	return t.UTC().Format(timeLayout)
}

func parseTime(s string) time.Time {
	t, err := time.Parse(readTimeLayout, s)
	if err != nil {
		// Should be unreachable: every write goes through formatTime, so a
		// parse failure here means the DB was written by something else.
		return time.Time{}
	}
	return t
}

func (s *sqliteStore) CreateUser(ctx context.Context, p CreateUserParams) (User, error) {
	row, err := s.q.CreateUser(ctx, sqlitegen.CreateUserParams{
		ID:          p.ID,
		Username:    p.Username,
		DisplayName: p.DisplayName,
		Email:       nullString(p.Email),
		IsAdmin:     boolToInt64(p.IsAdmin),
		CreatedAt:   formatTime(p.CreatedAt),
		UpdatedAt:   formatTime(p.UpdatedAt),
	})
	if err != nil {
		return User{}, err
	}
	return sqliteUserToDomain(row), nil
}

func (s *sqliteStore) GetUserByID(ctx context.Context, id string) (User, error) {
	row, err := s.q.GetUserByID(ctx, id)
	if err != nil {
		return User{}, mapNotFound(err)
	}
	return sqliteUserToDomain(row), nil
}

func (s *sqliteStore) GetUserByUsername(ctx context.Context, username string) (User, error) {
	row, err := s.q.GetUserByUsername(ctx, username)
	if err != nil {
		return User{}, mapNotFound(err)
	}
	return sqliteUserToDomain(row), nil
}

func (s *sqliteStore) CreateAuthIdentity(ctx context.Context, p CreateAuthIdentityParams) (AuthIdentity, error) {
	row, err := s.q.CreateAuthIdentity(ctx, sqlitegen.CreateAuthIdentityParams{
		ID:             p.ID,
		UserID:         p.UserID,
		Provider:       p.Provider,
		ProviderUserID: p.ProviderUserID,
		PasswordHash:   nullString(p.PasswordHash),
		CreatedAt:      formatTime(p.CreatedAt),
	})
	if err != nil {
		return AuthIdentity{}, err
	}
	return sqliteAuthIdentityToDomain(row), nil
}

func (s *sqliteStore) GetAuthIdentityByProvider(ctx context.Context, provider, providerUserID string) (AuthIdentity, error) {
	row, err := s.q.GetAuthIdentityByProvider(ctx, sqlitegen.GetAuthIdentityByProviderParams{
		Provider:       provider,
		ProviderUserID: providerUserID,
	})
	if err != nil {
		return AuthIdentity{}, mapNotFound(err)
	}
	return sqliteAuthIdentityToDomain(row), nil
}

func (s *sqliteStore) UpdateAuthIdentityPassword(ctx context.Context, provider, providerUserID, passwordHash string) error {
	return s.q.UpdateAuthIdentityPassword(ctx, sqlitegen.UpdateAuthIdentityPasswordParams{
		PasswordHash:   nullString(&passwordHash),
		Provider:       provider,
		ProviderUserID: providerUserID,
	})
}

func (s *sqliteStore) CreateSession(ctx context.Context, p CreateSessionParams) (Session, error) {
	row, err := s.q.CreateSession(ctx, sqlitegen.CreateSessionParams{
		ID:         p.ID,
		UserID:     p.UserID,
		CreatedAt:  formatTime(p.CreatedAt),
		ExpiresAt:  formatTime(p.ExpiresAt),
		LastSeenAt: formatTime(p.LastSeenAt),
		UserAgent:  nullString(p.UserAgent),
		Ip:         nullString(p.IP),
	})
	if err != nil {
		return Session{}, err
	}
	return sqliteSessionToDomain(row), nil
}

func (s *sqliteStore) GetSessionByID(ctx context.Context, id string) (Session, error) {
	row, err := s.q.GetSessionByID(ctx, id)
	if err != nil {
		return Session{}, mapNotFound(err)
	}
	return sqliteSessionToDomain(row), nil
}

func (s *sqliteStore) TouchSession(ctx context.Context, id string, lastSeenAt, expiresAt time.Time) error {
	return s.q.TouchSession(ctx, sqlitegen.TouchSessionParams{
		ID:         id,
		LastSeenAt: formatTime(lastSeenAt),
		ExpiresAt:  formatTime(expiresAt),
	})
}

func (s *sqliteStore) DeleteSession(ctx context.Context, id string) error {
	return s.q.DeleteSession(ctx, id)
}

func (s *sqliteStore) DeleteSessionsByUserID(ctx context.Context, userID string) error {
	return s.q.DeleteSessionsByUserID(ctx, userID)
}

func (s *sqliteStore) DeleteExpiredSessions(ctx context.Context, now time.Time) error {
	return s.q.DeleteExpiredSessions(ctx, formatTime(now))
}

func (s *sqliteStore) CountActiveSessions(ctx context.Context, now time.Time) (int64, error) {
	return s.q.CountActiveSessions(ctx, formatTime(now))
}

func (s *sqliteStore) InstanceCounts(ctx context.Context) (InstanceCounts, error) {
	row, err := s.q.InstanceCounts(ctx)
	if err != nil {
		return InstanceCounts{}, err
	}
	cats, err := s.q.CountLocationsByCategory(ctx)
	if err != nil {
		return InstanceCounts{}, err
	}
	c := InstanceCounts{
		Users:               row.Users,
		Trips:               row.Trips,
		Files:               row.Files,
		FileBytes:           row.FileBytes,
		Expenses:            row.Expenses,
		LocationsByCategory: make(map[string]int64, len(cats)),
	}
	for _, r := range cats {
		c.LocationsByCategory[r.Category] = r.LocationCount
	}
	return c, nil
}

func (s *sqliteStore) CountUsers(ctx context.Context) (int64, error) {
	return s.q.CountUsers(ctx)
}

// WithTx's BEGIN IMMEDIATE already holds the write lock; see db.openSQLite.
func (s *sqliteStore) LockUserCreation(ctx context.Context) error {
	return nil
}

func (s *sqliteStore) ListUsers(ctx context.Context) ([]UserWithTripCount, error) {
	rows, err := s.q.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	users := make([]UserWithTripCount, len(rows))
	for i, row := range rows {
		users[i] = UserWithTripCount{
			User: User{
				ID:          row.ID,
				Username:    row.Username,
				DisplayName: row.DisplayName,
				IsAdmin:     row.IsAdmin != 0,
				CreatedAt:   parseTime(row.CreatedAt),
			},
			TripCount: row.TripCount,
		}
	}
	return users, nil
}

func (s *sqliteStore) CountAdmins(ctx context.Context) (int64, error) {
	return s.q.CountAdmins(ctx, boolToInt64(true))
}

func (s *sqliteStore) UpdateUser(ctx context.Context, p UpdateUserParams) (User, error) {
	row, err := s.q.UpdateUser(ctx, sqlitegen.UpdateUserParams{
		ID:          p.ID,
		DisplayName: p.DisplayName,
		IsAdmin:     boolToInt64(p.IsAdmin),
		UpdatedAt:   formatTime(p.UpdatedAt),
	})
	if err != nil {
		return User{}, mapNotFound(err)
	}
	return sqliteUserToDomain(row), nil
}

func (s *sqliteStore) DeleteUser(ctx context.Context, id string) (bool, error) {
	n, err := s.q.DeleteUser(ctx, id)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *sqliteStore) GetAppSetting(ctx context.Context, name string) (string, error) {
	value, err := s.q.GetAppSetting(ctx, name)
	if err != nil {
		return "", mapNotFound(err)
	}
	return value, nil
}

func (s *sqliteStore) SetAppSetting(ctx context.Context, name, value string) error {
	return s.q.SetAppSetting(ctx, sqlitegen.SetAppSettingParams{Name: name, Value: value})
}

func (s *sqliteStore) SearchUsers(ctx context.Context, query string, limit int) ([]UserSummary, error) {
	rows, err := s.q.SearchUsers(ctx, sqlitegen.SearchUsersParams{
		Pattern:    likeContains(query),
		MaxResults: int64(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]UserSummary, len(rows))
	for i, row := range rows {
		out[i] = UserSummary{ID: row.ID, Username: row.Username, DisplayName: row.DisplayName}
	}
	return out, nil
}

func (s *sqliteStore) CreateTrip(ctx context.Context, p CreateTripParams) (Trip, error) {
	row, err := s.q.CreateTrip(ctx, sqlitegen.CreateTripParams{
		ID:        p.ID,
		OwnerID:   p.OwnerID,
		Title:     p.Title,
		StartDate: nullString(p.StartDate),
		EndDate:   nullString(p.EndDate),
		Subtitle:  nullString(p.Subtitle),
		Currency:  p.Currency,
		CreatedAt: formatTime(p.CreatedAt),
		UpdatedAt: formatTime(p.UpdatedAt),
	})
	if err != nil {
		return Trip{}, err
	}
	return sqliteTripToDomain(row), nil
}

func (s *sqliteStore) GetTripByID(ctx context.Context, id string) (Trip, error) {
	row, err := s.q.GetTripByID(ctx, id)
	if err != nil {
		return Trip{}, mapNotFound(err)
	}
	return sqliteTripToDomain(row), nil
}

func (s *sqliteStore) ListTripsForUser(ctx context.Context, userID string) ([]TripForUser, error) {
	rows, err := s.q.ListTripsForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	trips := make([]TripForUser, len(rows))
	for i, row := range rows {
		trips[i] = TripForUser{
			Trip: Trip{
				ID:             row.ID,
				OwnerID:        row.OwnerID,
				Title:          row.Title,
				StartDate:      strPtr(row.StartDate),
				EndDate:        strPtr(row.EndDate),
				PreviewImageID: strPtr(row.PreviewImageID),
				Subtitle:       strPtr(row.Subtitle),
				Currency:       row.Currency,
				CreatedAt:      parseTime(row.CreatedAt),
				UpdatedAt:      parseTime(row.UpdatedAt),
			},
			Role:             TripRole(row.Role),
			OwnerUsername:    row.OwnerUsername,
			OwnerDisplayName: row.OwnerDisplayName,
			MemberCount:      row.MemberCount,
		}
	}
	return trips, nil
}

func (s *sqliteStore) UpdateTrip(ctx context.Context, p UpdateTripParams) (Trip, error) {
	row, err := s.q.UpdateTrip(ctx, sqlitegen.UpdateTripParams{
		ID:        p.ID,
		Title:     p.Title,
		StartDate: nullString(p.StartDate),
		EndDate:   nullString(p.EndDate),
		Subtitle:  nullString(p.Subtitle),
		Currency:  p.Currency,
		UpdatedAt: formatTime(p.UpdatedAt),
	})
	if err != nil {
		return Trip{}, mapNotFound(err)
	}
	return sqliteTripToDomain(row), nil
}

// WithTx's BEGIN IMMEDIATE already holds the write lock; see db.openSQLite.
func (s *sqliteStore) LockTrip(ctx context.Context, id string) error {
	return nil
}

func (s *sqliteStore) LockAllTrips(ctx context.Context) error {
	return nil
}

func (s *sqliteStore) DeleteTrip(ctx context.Context, id, ownerID string) (bool, error) {
	n, err := s.q.DeleteTrip(ctx, sqlitegen.DeleteTripParams{ID: id, OwnerID: ownerID})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *sqliteStore) SetTripPreviewImage(ctx context.Context, id string, imageID *string, updatedAt time.Time) (Trip, error) {
	row, err := s.q.SetTripPreviewImage(ctx, sqlitegen.SetTripPreviewImageParams{
		ID:             id,
		PreviewImageID: nullString(imageID),
		UpdatedAt:      formatTime(updatedAt),
	})
	if err != nil {
		return Trip{}, mapNotFound(err)
	}
	return sqliteTripToDomain(row), nil
}

func (s *sqliteStore) GetTripMember(ctx context.Context, tripID, userID string) (TripMember, error) {
	row, err := s.q.GetTripMember(ctx, sqlitegen.GetTripMemberParams{TripID: tripID, UserID: userID})
	if err != nil {
		return TripMember{}, mapNotFound(err)
	}
	// GetTripMember does not join users, so the display fields stay empty here.
	// Callers that need them are listing people, and use ListTripMembers.
	return TripMember{
		TripID:    row.TripID,
		UserID:    row.UserID,
		Role:      TripRole(row.Role),
		CreatedAt: parseTime(row.CreatedAt),
	}, nil
}

func (s *sqliteStore) ListTripMembers(ctx context.Context, tripID string) ([]TripMember, error) {
	rows, err := s.q.ListTripMembers(ctx, tripID)
	if err != nil {
		return nil, err
	}
	members := make([]TripMember, len(rows))
	for i, row := range rows {
		members[i] = TripMember{
			TripID:      row.TripID,
			UserID:      row.UserID,
			Role:        TripRole(row.Role),
			CreatedAt:   parseTime(row.CreatedAt),
			Username:    row.Username,
			DisplayName: row.DisplayName,
		}
	}
	return members, nil
}

func (s *sqliteStore) UpsertTripMember(ctx context.Context, tripID, userID string, role TripRole, createdAt time.Time) (TripMember, error) {
	row, err := s.q.UpsertTripMember(ctx, sqlitegen.UpsertTripMemberParams{
		TripID:    tripID,
		UserID:    userID,
		Role:      string(role),
		CreatedAt: formatTime(createdAt),
	})
	if err != nil {
		return TripMember{}, err
	}
	return TripMember{
		TripID:    row.TripID,
		UserID:    row.UserID,
		Role:      TripRole(row.Role),
		CreatedAt: parseTime(row.CreatedAt),
	}, nil
}

func (s *sqliteStore) DeleteTripMember(ctx context.Context, tripID, userID string) (bool, error) {
	n, err := s.q.DeleteTripMember(ctx, sqlitegen.DeleteTripMemberParams{TripID: tripID, UserID: userID})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *sqliteStore) CountTripMembers(ctx context.Context, tripID string) (int64, error) {
	return s.q.CountTripMembers(ctx, tripID)
}

func boolToInt64(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *sqliteStore) CreateLocation(ctx context.Context, p CreateLocationParams) (Location, error) {
	row, err := s.q.CreateLocation(ctx, sqlitegen.CreateLocationParams{
		ID:        p.ID,
		TripID:    p.TripID,
		Category:  p.Category,
		Title:     p.Title,
		Notes:     nullString(p.Notes),
		ShowOnMap: boolToInt64(p.ShowOnMap),
		CreatedAt: formatTime(p.CreatedAt),
		UpdatedAt: formatTime(p.UpdatedAt),
	})
	if err != nil {
		return Location{}, err
	}
	return sqliteLocationToDomain(row), nil
}

func (s *sqliteStore) GetLocationByID(ctx context.Context, id string) (Location, error) {
	row, err := s.q.GetLocationByID(ctx, id)
	if err != nil {
		return Location{}, mapNotFound(err)
	}
	return sqliteLocationToDomain(row), nil
}

func (s *sqliteStore) ListLocationsByTrip(ctx context.Context, tripID string, category *string) ([]Location, error) {
	rows, err := s.q.ListLocationsByTrip(ctx, sqlitegen.ListLocationsByTripParams{
		TripID:   tripID,
		Category: nullString(category),
	})
	if err != nil {
		return nil, err
	}
	locations := make([]Location, len(rows))
	for i, row := range rows {
		locations[i] = sqliteLocationToDomain(row)
	}
	return locations, nil
}

func (s *sqliteStore) UpdateLocation(ctx context.Context, p UpdateLocationParams) (Location, error) {
	row, err := s.q.UpdateLocation(ctx, sqlitegen.UpdateLocationParams{
		ID:        p.ID,
		TripID:    p.TripID,
		Category:  p.Category,
		Title:     p.Title,
		Notes:     nullString(p.Notes),
		ShowOnMap: boolToInt64(p.ShowOnMap),
		UpdatedAt: formatTime(p.UpdatedAt),
	})
	if err != nil {
		return Location{}, mapNotFound(err)
	}
	return sqliteLocationToDomain(row), nil
}

func (s *sqliteStore) DeleteLocation(ctx context.Context, id, tripID string) (bool, error) {
	n, err := s.q.DeleteLocation(ctx, sqlitegen.DeleteLocationParams{ID: id, TripID: tripID})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *sqliteStore) SetLocationImage(ctx context.Context, id, tripID string, imageID *string, updatedAt time.Time) (Location, error) {
	row, err := s.q.SetLocationImage(ctx, sqlitegen.SetLocationImageParams{
		ID:        id,
		TripID:    tripID,
		ImageID:   nullString(imageID),
		UpdatedAt: formatTime(updatedAt),
	})
	if err != nil {
		return Location{}, mapNotFound(err)
	}
	return sqliteLocationToDomain(row), nil
}

func (s *sqliteStore) UpsertLocationGeo(ctx context.Context, p UpsertLocationGeoParams) (LocationGeo, error) {
	n, err := s.q.UpdateLocationGeo(ctx, sqlitegen.UpdateLocationGeoParams{
		LocationID: p.LocationID,
		Lat:        nullFloat64(p.Lat),
		Lng:        nullFloat64(p.Lng),
		Address:    nullString(p.Address),
		OsmType:    nullString(p.OSMType),
		OsmID:      nullString(p.OSMID),
	})
	if err != nil {
		return LocationGeo{}, err
	}
	if n > 0 {
		return s.GetLocationGeoByLocationID(ctx, p.LocationID)
	}

	row, err := s.q.InsertLocationGeo(ctx, sqlitegen.InsertLocationGeoParams{
		ID:         p.ID,
		LocationID: p.LocationID,
		Lat:        nullFloat64(p.Lat),
		Lng:        nullFloat64(p.Lng),
		Address:    nullString(p.Address),
		OsmType:    nullString(p.OSMType),
		OsmID:      nullString(p.OSMID),
	})
	if err != nil {
		return LocationGeo{}, err
	}
	return sqliteLocationGeoToDomain(row), nil
}

func (s *sqliteStore) GetLocationGeoByLocationID(ctx context.Context, locationID string) (LocationGeo, error) {
	row, err := s.q.GetLocationGeoByLocationID(ctx, locationID)
	if err != nil {
		return LocationGeo{}, mapNotFound(err)
	}
	return sqliteLocationGeoToDomain(row), nil
}

func (s *sqliteStore) CreateLocationLink(ctx context.Context, p CreateLocationLinkParams) (LocationLink, error) {
	row, err := s.q.CreateLocationLink(ctx, sqlitegen.CreateLocationLinkParams{
		ID:         p.ID,
		LocationID: p.LocationID,
		Url:        p.URL,
		Label:      nullString(p.Label),
		SortOrder:  int64(p.SortOrder),
	})
	if err != nil {
		return LocationLink{}, err
	}
	return sqliteLocationLinkToDomain(row), nil
}

func (s *sqliteStore) ListLocationLinksByLocation(ctx context.Context, locationID string) ([]LocationLink, error) {
	rows, err := s.q.ListLocationLinksByLocation(ctx, locationID)
	if err != nil {
		return nil, err
	}
	links := make([]LocationLink, len(rows))
	for i, row := range rows {
		links[i] = sqliteLocationLinkToDomain(row)
	}
	return links, nil
}

func (s *sqliteStore) DeleteLocationLink(ctx context.Context, id, locationID string) (bool, error) {
	n, err := s.q.DeleteLocationLink(ctx, sqlitegen.DeleteLocationLinkParams{ID: id, LocationID: locationID})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *sqliteStore) CreateLocationTag(ctx context.Context, locationID, tag string) error {
	return s.q.CreateLocationTag(ctx, sqlitegen.CreateLocationTagParams{LocationID: locationID, Tag: tag})
}

func (s *sqliteStore) ListLocationTagsByLocation(ctx context.Context, locationID string) ([]string, error) {
	tags, err := s.q.ListLocationTagsByLocation(ctx, locationID)
	if err != nil {
		return nil, err
	}
	// Never nil: the tag set is a JSON array on the wire, and a null there
	// would make "no tags" a different shape from "tags I removed".
	if tags == nil {
		tags = []string{}
	}
	return tags, nil
}

func (s *sqliteStore) ListLocationTagsByTrip(ctx context.Context, tripID string) ([]LocationTag, error) {
	rows, err := s.q.ListLocationTagsByTrip(ctx, tripID)
	if err != nil {
		return nil, err
	}
	tags := make([]LocationTag, len(rows))
	for i, row := range rows {
		tags[i] = LocationTag{LocationID: row.LocationID, Tag: row.Tag}
	}
	return tags, nil
}

func (s *sqliteStore) DeleteLocationTagsByLocation(ctx context.Context, locationID string) error {
	return s.q.DeleteLocationTagsByLocation(ctx, locationID)
}

func (s *sqliteStore) CreateMediaAsset(ctx context.Context, p CreateMediaAssetParams) (MediaAsset, error) {
	row, err := s.q.CreateMediaAsset(ctx, sqlitegen.CreateMediaAssetParams{
		ID:          p.ID,
		TripID:      p.TripID,
		Kind:        p.Kind,
		StoragePath: nullString(p.StoragePath),
		ExternalUrl: nullString(p.ExternalURL),
		ContentType: nullString(p.ContentType),
		Width:       nullInt64(p.Width),
		Height:      nullInt64(p.Height),
		SourceUrl:   nullString(p.SourceURL),
		Credit:      nullString(p.Credit),
		License:     nullString(p.License),
		CreatedAt:   formatTime(p.CreatedAt),
	})
	if err != nil {
		return MediaAsset{}, err
	}
	return sqliteMediaAssetToDomain(row), nil
}

func (s *sqliteStore) GetMediaAssetByID(ctx context.Context, id string) (MediaAsset, error) {
	row, err := s.q.GetMediaAssetByID(ctx, id)
	if err != nil {
		return MediaAsset{}, mapNotFound(err)
	}
	return sqliteMediaAssetToDomain(row), nil
}

func (s *sqliteStore) DeleteUnusedMediaAsset(ctx context.Context, id string) ([]string, error) {
	rows, err := s.q.DeleteUnusedMediaAsset(ctx, id)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, path := range rows {
		if path.Valid {
			paths = append(paths, path.String)
		}
	}
	return paths, nil
}

func sqliteMediaAssetToDomain(m sqlitegen.MediaAsset) MediaAsset {
	return MediaAsset{
		ID:          m.ID,
		TripID:      m.TripID,
		Kind:        m.Kind,
		StoragePath: strPtr(m.StoragePath),
		ExternalURL: strPtr(m.ExternalUrl),
		ContentType: strPtr(m.ContentType),
		SourceURL:   strPtr(m.SourceUrl),
		Credit:      strPtr(m.Credit),
		License:     strPtr(m.License),
		Width:       intPtr64(m.Width),
		Height:      intPtr64(m.Height),
		CreatedAt:   parseTime(m.CreatedAt),
	}
}

func (s *sqliteStore) ListMapLocations(ctx context.Context, tripID string) ([]MapLocation, error) {
	rows, err := s.q.ListMapLocationsByTrip(ctx, tripID)
	if err != nil {
		return nil, err
	}
	locations := make([]MapLocation, 0, len(rows))
	for _, row := range rows {
		if row.ShowOnMap == 0 {
			continue
		}
		locations = append(locations, MapLocation{
			ID:       row.ID,
			Category: row.Category,
			Title:    row.Title,
			Lat:      row.Lat.Float64,
			Lng:      row.Lng.Float64,
			Address:  strPtr(row.Address),
			ImageID:  strPtr(row.ImageID),
		})
	}
	return locations, nil
}

func (s *sqliteStore) ListLocationCoordinates(ctx context.Context, tripID string) ([]LocationCoordinate, error) {
	rows, err := s.q.ListLocationCoordinatesByTrip(ctx, tripID)
	if err != nil {
		return nil, err
	}
	out := make([]LocationCoordinate, 0, len(rows))
	for _, row := range rows {
		// The query already excludes NULL lat/lng, but the generated types are
		// still nullable because the columns are; a row that somehow arrived
		// without both is dropped rather than reported at 0,0.
		if !row.Lat.Valid || !row.Lng.Valid {
			continue
		}
		out = append(out, LocationCoordinate{LocationID: row.LocationID, Lat: row.Lat.Float64, Lng: row.Lng.Float64})
	}
	return out, nil
}

func (s *sqliteStore) UpsertItineraryDayNotes(ctx context.Context, newID, tripID, date string, notes *string) (ItineraryDay, error) {
	n, err := s.q.UpdateItineraryDayNotes(ctx, sqlitegen.UpdateItineraryDayNotesParams{
		TripID: tripID,
		Date:   date,
		Notes:  nullString(notes),
	})
	if err != nil {
		return ItineraryDay{}, err
	}
	if n > 0 {
		row, err := s.q.GetItineraryDayByTripAndDate(ctx, sqlitegen.GetItineraryDayByTripAndDateParams{TripID: tripID, Date: date})
		if err != nil {
			return ItineraryDay{}, err
		}
		return sqliteItineraryDayToDomain(row), nil
	}

	row, err := s.q.InsertItineraryDay(ctx, sqlitegen.InsertItineraryDayParams{
		ID:     newID,
		TripID: tripID,
		Date:   date,
		Notes:  nullString(notes),
	})
	if err != nil {
		return ItineraryDay{}, err
	}
	return sqliteItineraryDayToDomain(row), nil
}

func (s *sqliteStore) EnsureItineraryDay(ctx context.Context, newID, tripID, date string) (ItineraryDay, error) {
	err := s.q.InsertItineraryDayIfAbsent(ctx, sqlitegen.InsertItineraryDayIfAbsentParams{
		ID:     newID,
		TripID: tripID,
		Date:   date,
	})
	if err != nil {
		return ItineraryDay{}, err
	}
	row, err := s.q.GetItineraryDayByTripAndDate(ctx, sqlitegen.GetItineraryDayByTripAndDateParams{TripID: tripID, Date: date})
	if err != nil {
		return ItineraryDay{}, err
	}
	return sqliteItineraryDayToDomain(row), nil
}

func (s *sqliteStore) ListItineraryDaysByTrip(ctx context.Context, tripID string) ([]ItineraryDay, error) {
	rows, err := s.q.ListItineraryDaysByTrip(ctx, tripID)
	if err != nil {
		return nil, err
	}
	days := make([]ItineraryDay, len(rows))
	for i, row := range rows {
		days[i] = sqliteItineraryDayToDomain(row)
	}
	return days, nil
}

func (s *sqliteStore) GetItineraryDayByID(ctx context.Context, id string) (ItineraryDay, error) {
	row, err := s.q.GetItineraryDayByID(ctx, id)
	if err != nil {
		return ItineraryDay{}, mapNotFound(err)
	}
	return sqliteItineraryDayToDomain(row), nil
}

func (s *sqliteStore) DeleteItineraryDay(ctx context.Context, id, tripID string) (bool, error) {
	n, err := s.q.DeleteItineraryDay(ctx, sqlitegen.DeleteItineraryDayParams{ID: id, TripID: tripID})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *sqliteStore) CreateItineraryEntry(ctx context.Context, p CreateItineraryEntryParams) (ItineraryEntry, error) {
	row, err := s.q.CreateItineraryEntry(ctx, sqlitegen.CreateItineraryEntryParams{
		ID:             p.ID,
		ItineraryDayID: p.ItineraryDayID,
		LocationID:     p.LocationID,
		SortOrder:      int64(p.SortOrder),
		Note:           nullString(p.Note),
	})
	if err != nil {
		return ItineraryEntry{}, err
	}
	return sqliteItineraryEntryToDomain(row), nil
}

func (s *sqliteStore) ListItineraryEntriesByTrip(ctx context.Context, tripID string) ([]ItineraryEntryDetail, error) {
	rows, err := s.q.ListItineraryEntriesByTrip(ctx, tripID)
	if err != nil {
		return nil, err
	}
	entries := make([]ItineraryEntryDetail, len(rows))
	for i, row := range rows {
		entries[i] = ItineraryEntryDetail{
			ItineraryEntry: ItineraryEntry{
				ID:             row.ID,
				ItineraryDayID: row.ItineraryDayID,
				LocationID:     row.LocationID,
				SortOrder:      int(row.SortOrder),
				Note:           strPtr(row.Note),
			},
			LocationTitle:    row.LocationTitle,
			LocationCategory: row.LocationCategory,
			LocationImageID:  strPtr(row.LocationImageID),
		}
	}
	return entries, nil
}

func (s *sqliteStore) ListItineraryEntriesByDay(ctx context.Context, itineraryDayID string) ([]ItineraryEntry, error) {
	rows, err := s.q.ListItineraryEntriesByDay(ctx, itineraryDayID)
	if err != nil {
		return nil, err
	}
	entries := make([]ItineraryEntry, len(rows))
	for i, row := range rows {
		entries[i] = sqliteItineraryEntryToDomain(row)
	}
	return entries, nil
}

func (s *sqliteStore) SetItineraryEntrySortOrder(ctx context.Context, id, itineraryDayID string, sortOrder int) (bool, error) {
	n, err := s.q.SetItineraryEntrySortOrder(ctx, sqlitegen.SetItineraryEntrySortOrderParams{
		ID:             id,
		ItineraryDayID: itineraryDayID,
		SortOrder:      int64(sortOrder),
	})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *sqliteStore) SetItineraryEntryDay(ctx context.Context, id, fromDayID, toDayID string, sortOrder int) (bool, error) {
	n, err := s.q.SetItineraryEntryDay(ctx, sqlitegen.SetItineraryEntryDayParams{
		ID:                 id,
		FromItineraryDayID: fromDayID,
		ToItineraryDayID:   toDayID,
		SortOrder:          int64(sortOrder),
	})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *sqliteStore) DeleteItineraryEntry(ctx context.Context, id, itineraryDayID string) (bool, error) {
	n, err := s.q.DeleteItineraryEntry(ctx, sqlitegen.DeleteItineraryEntryParams{ID: id, ItineraryDayID: itineraryDayID})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *sqliteStore) ListItineraryDatesByLocation(ctx context.Context, locationID string) ([]LocationItineraryDate, error) {
	rows, err := s.q.ListItineraryDatesByLocation(ctx, locationID)
	if err != nil {
		return nil, err
	}
	dates := make([]LocationItineraryDate, len(rows))
	for i, row := range rows {
		dates[i] = LocationItineraryDate{
			LocationID: row.LocationID,
			EntryID:    row.EntryID,
			DayID:      row.DayID,
			Date:       row.Date,
			SortOrder:  int(row.SortOrder),
		}
	}
	return dates, nil
}

func (s *sqliteStore) ListLocationDatesByTrip(ctx context.Context, tripID string) ([]LocationItineraryDate, error) {
	rows, err := s.q.ListLocationDatesByTrip(ctx, tripID)
	if err != nil {
		return nil, err
	}
	dates := make([]LocationItineraryDate, len(rows))
	for i, row := range rows {
		dates[i] = LocationItineraryDate{
			LocationID: row.LocationID,
			EntryID:    row.EntryID,
			DayID:      row.DayID,
			Date:       row.Date,
			SortOrder:  int(row.SortOrder),
		}
	}
	return dates, nil
}

func sqliteItineraryDayToDomain(d sqlitegen.ItineraryDay) ItineraryDay {
	return ItineraryDay{
		ID:     d.ID,
		TripID: d.TripID,
		Date:   d.Date,
		Notes:  strPtr(d.Notes),
	}
}

func sqliteItineraryEntryToDomain(e sqlitegen.ItineraryEntry) ItineraryEntry {
	return ItineraryEntry{
		ID:             e.ID,
		ItineraryDayID: e.ItineraryDayID,
		LocationID:     e.LocationID,
		SortOrder:      int(e.SortOrder),
		Note:           strPtr(e.Note),
	}
}

func (s *sqliteStore) CreateFile(ctx context.Context, p CreateFileParams) (File, error) {
	row, err := s.q.CreateFile(ctx, sqlitegen.CreateFileParams{
		ID:          p.ID,
		TripID:      p.TripID,
		LocationID:  nullString(p.LocationID),
		Filename:    p.Filename,
		StoragePath: p.StoragePath,
		ContentType: nullString(p.ContentType),
		SizeBytes:   p.SizeBytes,
		UploadedAt:  formatTime(p.UploadedAt),
		Note:        nullString(p.Note),
		Visibility:  string(p.Visibility),
		OwnerUserID: nullString(p.OwnerUserID),
	})
	if err != nil {
		return File{}, err
	}
	return sqliteFileToDomain(row), nil
}

func (s *sqliteStore) GetFileByID(ctx context.Context, id string) (File, error) {
	row, err := s.q.GetFileByID(ctx, id)
	if err != nil {
		return File{}, mapNotFound(err)
	}
	return sqliteFileToDomain(row), nil
}

func (s *sqliteStore) ListTripFiles(ctx context.Context, tripID, userID string) ([]FileDetail, error) {
	rows, err := s.q.ListTripFiles(ctx, sqlitegen.ListTripFilesParams{TripID: tripID, UserID: nullString(&userID)})
	if err != nil {
		return nil, err
	}
	files := make([]FileDetail, len(rows))
	for i, row := range rows {
		files[i] = FileDetail{
			// The joined row is its own generated struct, so this can't go
			// through sqliteFileToDomain like the other file queries.
			File: File{
				ID:          row.ID,
				TripID:      row.TripID,
				LocationID:  strPtr(row.LocationID),
				Filename:    row.Filename,
				StoragePath: row.StoragePath,
				ContentType: strPtr(row.ContentType),
				SizeBytes:   row.SizeBytes,
				UploadedAt:  parseTime(row.UploadedAt),
				Note:        strPtr(row.Note),
				Visibility:  FileVisibility(row.Visibility),
				OwnerUserID: strPtr(row.OwnerUserID),
			},
			LocationTitle: strPtr(row.LocationTitle),
		}
	}
	return files, nil
}

func (s *sqliteStore) ListLocationFiles(ctx context.Context, locationID, userID string) ([]File, error) {
	rows, err := s.q.ListLocationFiles(ctx, sqlitegen.ListLocationFilesParams{LocationID: nullString(&locationID), UserID: nullString(&userID)})
	if err != nil {
		return nil, err
	}
	files := make([]File, len(rows))
	for i, row := range rows {
		files[i] = sqliteFileToDomain(row)
	}
	return files, nil
}

func (s *sqliteStore) UpdateFileNote(ctx context.Context, id, tripID string, note *string) (File, error) {
	row, err := s.q.UpdateFileNote(ctx, sqlitegen.UpdateFileNoteParams{
		Note:   nullString(note),
		ID:     id,
		TripID: tripID,
	})
	if err != nil {
		return File{}, mapNotFound(err)
	}
	return sqliteFileToDomain(row), nil
}

func (s *sqliteStore) SetFileVisibility(ctx context.Context, id, tripID string, visibility FileVisibility) (File, error) {
	row, err := s.q.SetFileVisibility(ctx, sqlitegen.SetFileVisibilityParams{
		Visibility: string(visibility),
		ID:         id,
		TripID:     tripID,
	})
	if err != nil {
		return File{}, mapNotFound(err)
	}
	return sqliteFileToDomain(row), nil
}

func (s *sqliteStore) ListPersonalFilesForUser(ctx context.Context, tripID, userID string) ([]File, error) {
	rows, err := s.q.ListPersonalFilesForUser(ctx, sqlitegen.ListPersonalFilesForUserParams{
		TripID: tripID,
		UserID: nullString(&userID),
	})
	if err != nil {
		return nil, err
	}
	files := make([]File, len(rows))
	for i, row := range rows {
		files[i] = sqliteFileToDomain(row)
	}
	return files, nil
}

func (s *sqliteStore) DeleteFile(ctx context.Context, id, tripID string) (bool, error) {
	n, err := s.q.DeleteFile(ctx, sqlitegen.DeleteFileParams{ID: id, TripID: tripID})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *sqliteStore) ListTripStoragePaths(ctx context.Context, tripID string) ([]string, error) {
	return s.q.ListTripStoragePaths(ctx, tripID)
}

func (s *sqliteStore) ListLocationStoragePaths(ctx context.Context, locationID string) ([]string, error) {
	return s.q.ListLocationStoragePaths(ctx, nullString(&locationID))
}

func (s *sqliteStore) ListOwnedTripsStoragePaths(ctx context.Context, ownerID string) ([]string, error) {
	return s.q.ListOwnedTripsStoragePaths(ctx, ownerID)
}

func (s *sqliteStore) DeletePersonalFilesByUser(ctx context.Context, userID string) ([]string, error) {
	return s.q.DeletePersonalFilesByUser(ctx, nullString(&userID))
}

func (s *sqliteStore) DeletePersonalChecklistsByUser(ctx context.Context, userID string) error {
	return s.q.DeletePersonalChecklistsByUser(ctx, nullString(&userID))
}

func (s *sqliteStore) CreateChecklist(ctx context.Context, p CreateChecklistParams) (Checklist, error) {
	row, err := s.q.CreateChecklist(ctx, sqlitegen.CreateChecklistParams{
		ID:          p.ID,
		TripID:      p.TripID,
		Title:       p.Title,
		SortOrder:   int64(p.SortOrder),
		Visibility:  string(p.Visibility),
		OwnerUserID: nullString(p.OwnerUserID),
		CreatedAt:   formatTime(p.CreatedAt),
	})
	if err != nil {
		return Checklist{}, err
	}
	return sqliteChecklistToDomain(row), nil
}

func (s *sqliteStore) GetChecklistByID(ctx context.Context, id string) (Checklist, error) {
	row, err := s.q.GetChecklistByID(ctx, id)
	if err != nil {
		return Checklist{}, mapNotFound(err)
	}
	return sqliteChecklistToDomain(row), nil
}

func (s *sqliteStore) ListChecklistsByTrip(ctx context.Context, tripID, userID string) ([]Checklist, error) {
	rows, err := s.q.ListChecklistsByTrip(ctx, sqlitegen.ListChecklistsByTripParams{TripID: tripID, UserID: nullString(&userID)})
	if err != nil {
		return nil, err
	}
	checklists := make([]Checklist, len(rows))
	for i, row := range rows {
		checklists[i] = sqliteChecklistToDomain(row)
	}
	return checklists, nil
}

func (s *sqliteStore) SetChecklistVisibility(ctx context.Context, id, tripID string, visibility ChecklistVisibility) (Checklist, error) {
	row, err := s.q.SetChecklistVisibility(ctx, sqlitegen.SetChecklistVisibilityParams{
		Visibility: string(visibility),
		ID:         id,
		TripID:     tripID,
	})
	if err != nil {
		return Checklist{}, mapNotFound(err)
	}
	return sqliteChecklistToDomain(row), nil
}

func (s *sqliteStore) UpdateChecklistTitle(ctx context.Context, id, tripID, title string) (Checklist, error) {
	row, err := s.q.UpdateChecklistTitle(ctx, sqlitegen.UpdateChecklistTitleParams{
		Title:  title,
		ID:     id,
		TripID: tripID,
	})
	if err != nil {
		return Checklist{}, mapNotFound(err)
	}
	return sqliteChecklistToDomain(row), nil
}

func (s *sqliteStore) ListPersonalChecklistsForUser(ctx context.Context, tripID, userID string) ([]Checklist, error) {
	rows, err := s.q.ListPersonalChecklistsForUser(ctx, sqlitegen.ListPersonalChecklistsForUserParams{
		TripID: tripID,
		UserID: nullString(&userID),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Checklist, len(rows))
	for i, row := range rows {
		out[i] = sqliteChecklistToDomain(row)
	}
	return out, nil
}

func (s *sqliteStore) DeleteChecklist(ctx context.Context, id, tripID string) (bool, error) {
	n, err := s.q.DeleteChecklist(ctx, sqlitegen.DeleteChecklistParams{ID: id, TripID: tripID})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *sqliteStore) CreateChecklistItem(ctx context.Context, p CreateChecklistItemParams) (ChecklistItem, error) {
	row, err := s.q.CreateChecklistItem(ctx, sqlitegen.CreateChecklistItemParams{
		ID:          p.ID,
		ChecklistID: p.ChecklistID,
		Text:        p.Text,
		Checked:     boolToInt64(p.Checked),
		SortOrder:   int64(p.SortOrder),
		CreatedAt:   formatTime(p.CreatedAt),
	})
	if err != nil {
		return ChecklistItem{}, err
	}
	return sqliteChecklistItemToDomain(row), nil
}

func (s *sqliteStore) ListChecklistItemsByChecklist(ctx context.Context, checklistID string) ([]ChecklistItem, error) {
	rows, err := s.q.ListChecklistItemsByChecklist(ctx, checklistID)
	if err != nil {
		return nil, err
	}
	items := make([]ChecklistItem, len(rows))
	for i, row := range rows {
		items[i] = sqliteChecklistItemToDomain(row)
	}
	return items, nil
}

func (s *sqliteStore) SetChecklistItemChecked(ctx context.Context, id, checklistID string, checked bool) (ChecklistItem, error) {
	row, err := s.q.SetChecklistItemChecked(ctx, sqlitegen.SetChecklistItemCheckedParams{
		ID:          id,
		ChecklistID: checklistID,
		Checked:     boolToInt64(checked),
	})
	if err != nil {
		return ChecklistItem{}, mapNotFound(err)
	}
	return sqliteChecklistItemToDomain(row), nil
}

func (s *sqliteStore) UpdateChecklistItemText(ctx context.Context, id, checklistID, text string) (ChecklistItem, error) {
	row, err := s.q.UpdateChecklistItemText(ctx, sqlitegen.UpdateChecklistItemTextParams{
		Text:        text,
		ID:          id,
		ChecklistID: checklistID,
	})
	if err != nil {
		return ChecklistItem{}, mapNotFound(err)
	}
	return sqliteChecklistItemToDomain(row), nil
}

func (s *sqliteStore) DeleteChecklistItem(ctx context.Context, id, checklistID string) (bool, error) {
	n, err := s.q.DeleteChecklistItem(ctx, sqlitegen.DeleteChecklistItemParams{ID: id, ChecklistID: checklistID})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func sqliteChecklistToDomain(c sqlitegen.Checklist) Checklist {
	return Checklist{
		ID:          c.ID,
		TripID:      c.TripID,
		Title:       c.Title,
		SortOrder:   int(c.SortOrder),
		CreatedAt:   parseTime(c.CreatedAt),
		Visibility:  ChecklistVisibility(c.Visibility),
		OwnerUserID: strPtr(c.OwnerUserID),
	}
}

func sqliteChecklistItemToDomain(c sqlitegen.ChecklistItem) ChecklistItem {
	return ChecklistItem{
		ID:          c.ID,
		ChecklistID: c.ChecklistID,
		Text:        c.Text,
		Checked:     c.Checked != 0,
		SortOrder:   int(c.SortOrder),
		CreatedAt:   parseTime(c.CreatedAt),
	}
}

// The trip notepad. UpsertTripNote is update-then-insert rather than an
// ON CONFLICT upsert, following UpsertItineraryDayNotes above: sqlc does not
// substitute named arguments inside ON CONFLICT ... DO UPDATE (see CLAUDE.md),
// and two statements on a path taken once per save is not worth working around
// that for.
func (s *sqliteStore) GetTripNote(ctx context.Context, tripID string) (TripNote, error) {
	row, err := s.q.GetTripNote(ctx, tripID)
	if err != nil {
		return TripNote{}, mapNotFound(err)
	}
	return sqliteTripNoteToDomain(row), nil
}

func (s *sqliteStore) UpsertTripNote(ctx context.Context, p UpsertTripNoteParams) (TripNote, error) {
	n, err := s.q.UpdateTripNote(ctx, sqlitegen.UpdateTripNoteParams{
		Body:      p.Body,
		UpdatedAt: formatTime(p.UpdatedAt),
		UpdatedBy: nullString(p.UpdatedBy),
		TripID:    p.TripID,
	})
	if err != nil {
		return TripNote{}, err
	}
	if n > 0 {
		row, err := s.q.GetTripNote(ctx, p.TripID)
		if err != nil {
			return TripNote{}, err
		}
		return sqliteTripNoteToDomain(row), nil
	}
	row, err := s.q.InsertTripNote(ctx, sqlitegen.InsertTripNoteParams{
		TripID:    p.TripID,
		Body:      p.Body,
		UpdatedAt: formatTime(p.UpdatedAt),
		UpdatedBy: nullString(p.UpdatedBy),
	})
	if err != nil {
		return TripNote{}, err
	}
	return sqliteTripNoteToDomain(row), nil
}

func (s *sqliteStore) DeleteTripNote(ctx context.Context, tripID string) (bool, error) {
	n, err := s.q.DeleteTripNote(ctx, tripID)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func sqliteTripNoteToDomain(n sqlitegen.TripNote) TripNote {
	return TripNote{
		TripID:    n.TripID,
		Body:      n.Body,
		UpdatedAt: parseTime(n.UpdatedAt),
		UpdatedBy: strPtr(n.UpdatedBy),
	}
}

func sqliteFileToDomain(d sqlitegen.File) File {
	return File{
		ID:          d.ID,
		TripID:      d.TripID,
		LocationID:  strPtr(d.LocationID),
		Filename:    d.Filename,
		StoragePath: d.StoragePath,
		ContentType: strPtr(d.ContentType),
		SizeBytes:   d.SizeBytes,
		UploadedAt:  parseTime(d.UploadedAt),
		Note:        strPtr(d.Note),
		Visibility:  FileVisibility(d.Visibility),
		OwnerUserID: strPtr(d.OwnerUserID),
	}
}

func (s *sqliteStore) WithTx(ctx context.Context, fn func(Store) error) error {
	conn, ok := s.db.(*sql.DB)
	if !ok {
		return errors.New("sqliteStore.WithTx: not backed by *sql.DB")
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	txStore := &sqliteStore{q: s.q.WithTx(tx), db: tx}
	if err := fn(txStore); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: %w", ErrCommit, err)
	}
	return nil
}

func mapNotFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func sqliteUserToDomain(u sqlitegen.User) User {
	return User{
		ID:          u.ID,
		Username:    u.Username,
		DisplayName: u.DisplayName,
		Email:       strPtr(u.Email),
		IsAdmin:     u.IsAdmin != 0,
		CreatedAt:   parseTime(u.CreatedAt),
		UpdatedAt:   parseTime(u.UpdatedAt),
	}
}

func sqliteAuthIdentityToDomain(a sqlitegen.AuthIdentity) AuthIdentity {
	return AuthIdentity{
		ID:             a.ID,
		UserID:         a.UserID,
		Provider:       a.Provider,
		ProviderUserID: a.ProviderUserID,
		PasswordHash:   strPtr(a.PasswordHash),
		CreatedAt:      parseTime(a.CreatedAt),
	}
}

func sqliteLocationToDomain(i sqlitegen.Location) Location {
	return Location{
		ID:        i.ID,
		TripID:    i.TripID,
		Category:  i.Category,
		Title:     i.Title,
		Notes:     strPtr(i.Notes),
		ImageID:   strPtr(i.ImageID),
		ShowOnMap: i.ShowOnMap != 0,
		CreatedAt: parseTime(i.CreatedAt),
		UpdatedAt: parseTime(i.UpdatedAt),
	}
}

func sqliteLocationGeoToDomain(l sqlitegen.LocationGeo) LocationGeo {
	return LocationGeo{
		ID:         l.ID,
		LocationID: l.LocationID,
		Lat:        floatPtr(l.Lat),
		Lng:        floatPtr(l.Lng),
		Address:    strPtr(l.Address),
		OSMType:    strPtr(l.OsmType),
		OSMID:      strPtr(l.OsmID),
	}
}

func sqliteLocationLinkToDomain(l sqlitegen.LocationLink) LocationLink {
	return LocationLink{
		ID:         l.ID,
		LocationID: l.LocationID,
		URL:        l.Url,
		Label:      strPtr(l.Label),
		SortOrder:  int(l.SortOrder),
	}
}

func (s *sqliteStore) CreateExpense(ctx context.Context, p CreateExpenseParams) (Expense, error) {
	row, err := s.q.CreateExpense(ctx, sqlitegen.CreateExpenseParams{
		ID:          p.ID,
		TripID:      p.TripID,
		Title:       p.Title,
		AmountMinor: p.AmountMinor,
		Currency:    nullString(p.Currency),
		SpentOn:     p.SpentOn,
		PayerUserID: nullString(p.PayerUserID),
		LocationID:  nullString(p.LocationID),
		CreatedAt:   formatTime(p.CreatedAt),
	})
	if err != nil {
		return Expense{}, err
	}
	return sqliteExpenseToDomain(row), nil
}

func (s *sqliteStore) GetExpenseByID(ctx context.Context, id string) (Expense, error) {
	row, err := s.q.GetExpenseByID(ctx, id)
	if err != nil {
		return Expense{}, mapNotFound(err)
	}
	return sqliteExpenseToDomain(row), nil
}

func (s *sqliteStore) ListExpensesByTrip(ctx context.Context, tripID string) ([]Expense, error) {
	rows, err := s.q.ListExpensesByTrip(ctx, tripID)
	if err != nil {
		return nil, err
	}
	expenses := make([]Expense, len(rows))
	for i, row := range rows {
		expenses[i] = sqliteExpenseToDomain(row)
	}
	return expenses, nil
}

func (s *sqliteStore) UpdateExpense(ctx context.Context, p UpdateExpenseParams) (Expense, error) {
	row, err := s.q.UpdateExpense(ctx, sqlitegen.UpdateExpenseParams{
		ID:          p.ID,
		TripID:      p.TripID,
		Title:       p.Title,
		AmountMinor: p.AmountMinor,
		Currency:    nullString(p.Currency),
		SpentOn:     p.SpentOn,
		PayerUserID: nullString(p.PayerUserID),
		LocationID:  nullString(p.LocationID),
	})
	if err != nil {
		return Expense{}, mapNotFound(err)
	}
	return sqliteExpenseToDomain(row), nil
}

func (s *sqliteStore) DeleteExpense(ctx context.Context, id, tripID string) (bool, error) {
	n, err := s.q.DeleteExpense(ctx, sqlitegen.DeleteExpenseParams{ID: id, TripID: tripID})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *sqliteStore) CreateExpenseShare(ctx context.Context, expenseID, userID string) error {
	return s.q.CreateExpenseShare(ctx, sqlitegen.CreateExpenseShareParams{ExpenseID: expenseID, UserID: userID})
}

func (s *sqliteStore) DeleteExpenseSharesByExpense(ctx context.Context, expenseID string) error {
	return s.q.DeleteExpenseSharesByExpense(ctx, expenseID)
}

func (s *sqliteStore) ListExpenseShareUsers(ctx context.Context, expenseID string) ([]string, error) {
	return s.q.ListExpenseSharesByExpense(ctx, expenseID)
}

func (s *sqliteStore) ListExpenseSharesByTrip(ctx context.Context, tripID string) ([]ExpenseShare, error) {
	rows, err := s.q.ListExpenseSharesByTrip(ctx, tripID)
	if err != nil {
		return nil, err
	}
	shares := make([]ExpenseShare, len(rows))
	for i, row := range rows {
		shares[i] = ExpenseShare{ExpenseID: row.ExpenseID, UserID: row.UserID}
	}
	return shares, nil
}

func (s *sqliteStore) ListTripCurrencies(ctx context.Context, tripID string) ([]TripCurrency, error) {
	rows, err := s.q.ListTripCurrencies(ctx, tripID)
	if err != nil {
		return nil, err
	}
	currencies := make([]TripCurrency, len(rows))
	for i, row := range rows {
		currencies[i] = sqliteTripCurrencyToDomain(row)
	}
	return currencies, nil
}

func (s *sqliteStore) CreateTripCurrency(ctx context.Context, p CreateTripCurrencyParams) (TripCurrency, error) {
	row, err := s.q.CreateTripCurrency(ctx, sqlitegen.CreateTripCurrencyParams{
		TripID:    p.TripID,
		Code:      p.Code,
		RatePpb:   p.RatePPB,
		CreatedAt: formatTime(p.CreatedAt),
	})
	if err != nil {
		return TripCurrency{}, err
	}
	return sqliteTripCurrencyToDomain(row), nil
}

func (s *sqliteStore) DeleteTripCurrenciesByTrip(ctx context.Context, tripID string) error {
	return s.q.DeleteTripCurrenciesByTrip(ctx, tripID)
}

func (s *sqliteStore) CountExpensesByCurrency(ctx context.Context, tripID string) ([]CurrencyUsage, error) {
	rows, err := s.q.CountExpensesByCurrency(ctx, tripID)
	if err != nil {
		return nil, err
	}
	usage := make([]CurrencyUsage, 0, len(rows))
	for _, row := range rows {
		// The query already excludes NULL, so a row without a code cannot
		// happen; skipping rather than dereferencing keeps it that way if the
		// predicate is ever loosened.
		if !row.Currency.Valid {
			continue
		}
		usage = append(usage, CurrencyUsage{Code: row.Currency.String, ExpenseCount: row.ExpenseCount})
	}
	return usage, nil
}

func sqliteTripCurrencyToDomain(c sqlitegen.TripCurrency) TripCurrency {
	return TripCurrency{
		TripID:    c.TripID,
		Code:      c.Code,
		RatePPB:   c.RatePpb,
		CreatedAt: parseTime(c.CreatedAt),
	}
}

func sqliteExpenseToDomain(e sqlitegen.Expense) Expense {
	return Expense{
		ID:          e.ID,
		TripID:      e.TripID,
		Title:       e.Title,
		AmountMinor: e.AmountMinor,
		Currency:    strPtr(e.Currency),
		SpentOn:     e.SpentOn,
		PayerUserID: strPtr(e.PayerUserID),
		LocationID:  strPtr(e.LocationID),
		CreatedAt:   parseTime(e.CreatedAt),
	}
}

func sqliteTripToDomain(t sqlitegen.Trip) Trip {
	return Trip{
		ID:             t.ID,
		OwnerID:        t.OwnerID,
		Title:          t.Title,
		StartDate:      strPtr(t.StartDate),
		EndDate:        strPtr(t.EndDate),
		PreviewImageID: strPtr(t.PreviewImageID),
		Subtitle:       strPtr(t.Subtitle),
		Currency:       t.Currency,
		CreatedAt:      parseTime(t.CreatedAt),
		UpdatedAt:      parseTime(t.UpdatedAt),
	}
}

func sqliteSessionToDomain(s sqlitegen.Session) Session {
	return Session{
		ID:         s.ID,
		UserID:     s.UserID,
		CreatedAt:  parseTime(s.CreatedAt),
		ExpiresAt:  parseTime(s.ExpiresAt),
		LastSeenAt: parseTime(s.LastSeenAt),
		UserAgent:  strPtr(s.UserAgent),
		IP:         strPtr(s.Ip),
	}
}
