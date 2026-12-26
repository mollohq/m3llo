package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The read RPCs of the admin pages (specs/04-BACKEND.md section 4.8): the
// users, one user, the crews, and the crew records that the crew funnel reads.
// Server-to-server only. They only read.

const (
	adminReadDefaultPage = 50
	adminReadMaxPage     = 100
	// adminReadMaxPageNumber bounds the offset, so a page number cannot
	// overflow it.
	adminReadMaxPageNumber = 1_000_000
	// adminReadMaxQuery is in bytes. A name and an id are shorter.
	adminReadMaxQuery = 200
	// adminUserMaxCrewPages bounds the crews of one user: 1,000.
	adminUserMaxCrewPages = 10
)

// adminUserSorts and adminCrewSorts hold every ORDER BY that a list can have.
// The payload picks one by name, so no text of a payload reaches a statement.
// The id makes the order the same on each page.
var adminUserSorts = map[string]string{
	"newest": "create_time DESC, id",
	"oldest": "create_time, id",
	"name":   "lower(COALESCE(NULLIF(display_name, ''), username)), id",
}

var adminCrewSorts = map[string]string{
	"newest":  "create_time DESC, id",
	"oldest":  "create_time, id",
	"name":    "lower(name), id",
	"members": "edge_count DESC, lower(name), id",
}

// adminCrewRecordCollections are the collections that admin_crew_records
// reads. Each one holds a document per crew, with the crew id as the key. Never
// add a collection with a token, a message or a key in it.
var adminCrewRecordCollections = map[string]bool{
	CrewEventsCollection:   true,
	CrewQuestsCollection:   true,
	CrewClipsCollection:    true,
	CrewLastSeenCollection: true,
	CrewProfileCollection:  true,
	CrewEmojiCollection:    true,
}

func adminCrewRecordNames() []string {
	names := make([]string, 0, len(adminCrewRecordCollections))
	for name := range adminCrewRecordCollections {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ---------------------------------------------------------------------------
// Wire format
// ---------------------------------------------------------------------------

type adminListRequest struct {
	Query    string `json:"query"`
	Sort     string `json:"sort"`
	Page     int    `json:"page"`
	PageSize int    `json:"page_size"`
}

// AdminUserRow is one user in a list. Every time is RFC 3339 in UTC.
type AdminUserRow struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url"`
	Online      bool   `json:"online"`
	Friends     int    `json:"friends"`
	Created     string `json:"created"`
	Banned      bool   `json:"banned"`
}

// AdminUsers is the answer of admin_users. Total counts every page.
type AdminUsers struct {
	Users []AdminUserRow `json:"users"`
	Total int            `json:"total"`
}

// AdminDevice says which kind of id a device has. The id is a credential, so
// the whole of it stays in Nakama.
type AdminDevice struct {
	Starts string `json:"starts"`
	Length int    `json:"length"`
}

func adminDevice(id string) AdminDevice {
	letters := []rune(id)
	return AdminDevice{Starts: string(letters[:min(8, len(letters)/2)]), Length: len(letters)}
}

// AdminAccount is one user with the account data. Providers has the names of
// the linked sign-ins, never the id that a provider gives the person.
type AdminAccount struct {
	AdminUserRow
	Updated   string        `json:"updated"`
	Location  string        `json:"location"`
	Timezone  string        `json:"timezone"`
	Metadata  string        `json:"metadata"`
	Email     string        `json:"email"`
	CustomID  string        `json:"custom_id"`
	Wallet    string        `json:"wallet"`
	Devices   []AdminDevice `json:"devices"`
	Providers []string      `json:"providers"`
	Ban       *accountBan   `json:"ban"`
}

// AdminUserCrew is a crew of a user, with the role of the user in it.
type AdminUserCrew struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Members     int    `json:"member_count"`
	Open        bool   `json:"open"`
	Created     string `json:"created"`
	Role        string `json:"role"`
}

// AdminUserRead is the answer of admin_user.
type AdminUserRead struct {
	Account AdminAccount    `json:"account"`
	Crews   []AdminUserCrew `json:"crews"`
}

type AdminCrew struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	CreatorID   string `json:"creator_id"`
	Metadata    string `json:"metadata"`
	Members     int    `json:"member_count"`
	MaxMembers  int    `json:"max_count"`
	Open        bool   `json:"open"`
	Created     string `json:"created"`
}

// AdminCrews is the answer of admin_crews. OpenTotal is the part of Total that
// anybody can join.
type AdminCrews struct {
	Crews     []AdminCrew `json:"crews"`
	Total     int         `json:"total"`
	OpenTotal int         `json:"open_total"`
}

type AdminCrewRecord struct {
	Key        string `json:"key"`
	UserID     string `json:"user_id"`
	Value      string `json:"value"`
	Version    string `json:"version"`
	CreateTime string `json:"create_time"`
	UpdateTime string `json:"update_time"`
}

// AdminCrewRecords is the answer of admin_crew_records. An empty NextCursor is
// the end of the collection.
type AdminCrewRecords struct {
	Objects    []AdminCrewRecord `json:"objects"`
	NextCursor string            `json:"next_cursor"`
}

// ---------------------------------------------------------------------------
// The RPCs
// ---------------------------------------------------------------------------

// AdminUsersRPC gives one page of the users. The query is a part of a username,
// a display name or a user id.
func AdminUsersRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_users"); err != nil {
		return "", err
	}
	var req adminListRequest
	if err := parseAdminRead(payload, &req); err != nil {
		return "", err
	}
	order, err := req.clean(adminUserSorts)
	if err != nil {
		return "", err
	}
	out, err := adminUsersPage(ctx, db, req, order)
	if err != nil {
		return "", adminReadFailed(logger, "admin_users", err)
	}
	if err := markOnline(ctx, nk, out.Users); err != nil {
		return "", adminReadFailed(logger, "admin_users", err)
	}
	return adminReadAnswer(out)
}

// AdminUserRPC gives one account and its crews.
func AdminUserRPC(ctx context.Context, logger runtime.Logger, _ *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_user"); err != nil {
		return "", err
	}
	var req struct {
		UserID string `json:"user_id"`
	}
	if err := parseAdminRead(payload, &req); err != nil {
		return "", err
	}
	if !builtinUUID.MatchString(req.UserID) {
		return "", runtime.NewError("user_id must be a user id", 3) // INVALID_ARGUMENT
	}
	// The list form: it answers an unknown id with no account, not an error.
	accounts, err := nk.AccountsGetId(ctx, []string{req.UserID}, nil)
	if err != nil {
		return "", adminReadFailed(logger, "admin_user", err)
	}
	if len(accounts) == 0 || accounts[0].GetUser() == nil {
		return "", runtime.NewError("user not found", 5) // NOT_FOUND
	}
	crews, err := adminUserCrews(ctx, nk, req.UserID)
	if err != nil {
		return "", adminReadFailed(logger, "admin_user", err)
	}
	account := adminAccount(accounts[0])
	if account.Banned {
		account.Ban = readAccountBan(ctx, nk, req.UserID, accounts[0].GetDisableTime().AsTime())
	}
	return adminReadAnswer(AdminUserRead{Account: account, Crews: crews})
}

// AdminCrewsRPC gives one page of the crews, or the crews with the given ids. A
// crew that is not there is not in the answer.
func AdminCrewsRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, _ runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_crews"); err != nil {
		return "", err
	}
	var req struct {
		adminListRequest
		CrewIDs []string `json:"crew_ids"`
	}
	if err := parseAdminRead(payload, &req); err != nil {
		return "", err
	}
	order, err := req.clean(adminCrewSorts)
	if err != nil {
		return "", err
	}
	if len(req.CrewIDs) > adminReadMaxPage {
		return "", runtime.NewError("too many crew_ids", 3) // INVALID_ARGUMENT
	}
	for _, id := range req.CrewIDs {
		if !builtinUUID.MatchString(id) {
			return "", runtime.NewError("crew_ids must be crew ids", 3) // INVALID_ARGUMENT
		}
	}
	var out *AdminCrews
	if req.CrewIDs != nil {
		out, err = adminCrewsByID(ctx, db, req.CrewIDs)
	} else {
		out, err = adminCrewsPage(ctx, db, req.adminListRequest, order)
	}
	if err != nil {
		return "", adminReadFailed(logger, "admin_crews", err)
	}
	return adminReadAnswer(out)
}

// AdminCrewRecordsRPC gives one page of a crew collection, for the crew funnel.
func AdminCrewRecordsRPC(ctx context.Context, logger runtime.Logger, _ *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_crew_records"); err != nil {
		return "", err
	}
	var req struct {
		Collection string `json:"collection"`
		Cursor     string `json:"cursor"`
	}
	if err := parseAdminRead(payload, &req); err != nil {
		return "", err
	}
	if !adminCrewRecordCollections[req.Collection] {
		return "", runtime.NewError("collection must be one of "+strings.Join(adminCrewRecordNames(), ", "), 3) // INVALID_ARGUMENT
	}
	// No owner: the last seen records belong to the members.
	objects, next, err := nk.StorageList(ctx, "", "", req.Collection, 100, req.Cursor)
	if err != nil {
		// Nakama has no error value for a bad cursor, only this text. The
		// format of a cursor changes with its version, so a caller must be
		// able to tell an old cursor from a failure and start again.
		if req.Cursor != "" && strings.Contains(strings.ToLower(err.Error()), "cursor") {
			return "", runtime.NewError("cursor is not valid", 3) // INVALID_ARGUMENT
		}
		return "", adminReadFailed(logger, "admin_crew_records", err)
	}
	out := AdminCrewRecords{Objects: make([]AdminCrewRecord, 0, len(objects)), NextCursor: next}
	for _, o := range objects {
		out.Objects = append(out.Objects, AdminCrewRecord{
			Key: o.GetKey(), UserID: o.GetUserId(), Value: o.GetValue(), Version: o.GetVersion(),
			CreateTime: protoTime(o.GetCreateTime()), UpdateTime: protoTime(o.GetUpdateTime()),
		})
	}
	return adminReadAnswer(out)
}

// ---------------------------------------------------------------------------
// Payload and answer
// ---------------------------------------------------------------------------

// parseAdminRead reads a payload. No payload is the same as {}.
func parseAdminRead(payload string, into any) error {
	if payload == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(payload), into); err != nil {
		return runtime.NewError("invalid payload", 3) // INVALID_ARGUMENT
	}
	return nil
}

// clean checks a list request, puts a wrong page number or size back in range,
// and returns the ORDER BY of the sort.
func (r *adminListRequest) clean(sorts map[string]string) (string, error) {
	if r.Sort == "" {
		r.Sort = "newest"
	}
	order, ok := sorts[r.Sort]
	if !ok {
		return "", runtime.NewError("unknown sort", 3) // INVALID_ARGUMENT
	}
	r.Query = strings.TrimSpace(r.Query)
	// PostgreSQL refuses a text with a NUL.
	if len(r.Query) > adminReadMaxQuery || strings.ContainsRune(r.Query, 0) {
		return "", runtime.NewError("invalid query", 3) // INVALID_ARGUMENT
	}
	if r.PageSize <= 0 {
		r.PageSize = adminReadDefaultPage
	}
	r.PageSize = min(r.PageSize, adminReadMaxPage)
	r.Page = min(max(r.Page, 1), adminReadMaxPageNumber)
	return order, nil
}

func (r *adminListRequest) offset() int { return (r.Page - 1) * r.PageSize }

// adminReadFailed writes the detail to the log. The caller gets none of it.
func adminReadFailed(logger runtime.Logger, rpc string, err error) error {
	logger.Error("%s: read failed: %v", rpc, err)
	return runtime.NewError("read failed", 13) // INTERNAL
}

func adminReadAnswer(v any) (string, error) {
	out, err := json.Marshal(v)
	if err != nil {
		return "", runtime.NewError("failed to encode the answer", 13) // INTERNAL
	}
	return string(out), nil
}

func adminTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func protoTime(t *timestamppb.Timestamp) string {
	if t == nil {
		return ""
	}
	return adminTime(t.AsTime())
}

// ---------------------------------------------------------------------------
// Users
// ---------------------------------------------------------------------------

// A plain part of the text, not a LIKE: a "%" or a "_" in the query is a
// letter. An empty query is a part of every text.
const adminUserMatch = `id != $1
		AND position(lower($2::text) IN lower(username || ' ' || COALESCE(display_name, '') || ' ' || id::text)) > 0`

// adminUserColumns are the columns of an AdminUserRow, from users u.
// scanAdminUser reads them.
const adminUserColumns = `u.id, u.username, COALESCE(u.display_name, ''), COALESCE(u.avatar_url, ''), u.edge_count, u.create_time, u.disable_time > to_timestamp(0)`

func scanAdminUser(rows *sql.Rows, more ...any) (AdminUserRow, error) {
	var u AdminUserRow
	var created time.Time
	into := append([]any{&u.ID, &u.Username, &u.DisplayName, &u.AvatarURL, &u.Friends, &created, &u.Banned}, more...)
	if err := rows.Scan(into...); err != nil {
		return u, err
	}
	u.Created = adminTime(created)
	return u, nil
}

func adminUsersPage(ctx context.Context, db *sql.DB, req adminListRequest, order string) (*AdminUsers, error) {
	out := &AdminUsers{Users: []AdminUserRow{}}
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE `+adminUserMatch, systemUserID, req.Query).Scan(&out.Total)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT `+adminUserColumns+`
		FROM users u
		WHERE `+adminUserMatch+`
		ORDER BY `+order+`
		LIMIT $3 OFFSET $4`, systemUserID, req.Query, req.PageSize, req.offset(),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		u, err := scanAdminUser(rows)
		if err != nil {
			return nil, err
		}
		out.Users = append(out.Users, u)
	}
	return out, rows.Err()
}

// markOnline sets Online. Only Nakama knows it: it is in no table.
func markOnline(ctx context.Context, nk runtime.NakamaModule, users []AdminUserRow) error {
	if len(users) == 0 {
		return nil
	}
	ids := make([]string, len(users))
	for i, u := range users {
		ids[i] = u.ID
	}
	found, err := nk.UsersGetId(ctx, ids, nil)
	if err != nil {
		return err
	}
	online := map[string]bool{}
	for _, u := range found {
		online[u.GetId()] = u.GetOnline()
	}
	for i := range users {
		users[i].Online = online[users[i].ID]
	}
	return nil
}

func adminAccount(a *api.Account) AdminAccount {
	u := a.GetUser()
	out := AdminAccount{
		AdminUserRow: AdminUserRow{
			ID: u.GetId(), Username: u.GetUsername(), DisplayName: u.GetDisplayName(), AvatarURL: u.GetAvatarUrl(),
			Online: u.GetOnline(), Friends: int(u.GetEdgeCount()), Created: protoTime(u.GetCreateTime()),
			Banned: a.GetDisableTime().GetSeconds() > 0,
		},
		Updated: protoTime(u.GetUpdateTime()), Location: u.GetLocation(), Timezone: u.GetTimezone(), Metadata: u.GetMetadata(),
		Email: a.GetEmail(), CustomID: a.GetCustomId(), Wallet: a.GetWallet(),
		Devices: []AdminDevice{}, Providers: []string{},
	}
	for _, d := range a.GetDevices() {
		out.Devices = append(out.Devices, adminDevice(d.GetId()))
	}
	for _, p := range []struct{ name, id string }{
		{"steam", u.GetSteamId()},
		{"google", u.GetGoogleId()},
		{"apple", u.GetAppleId()},
		{"facebook", u.GetFacebookId()},
		{"gamecenter", u.GetGamecenterId()},
		{"fb_instant", u.GetFacebookInstantGameId()},
	} {
		if p.id != "" {
			out.Providers = append(out.Providers, p.name)
		}
	}
	return out
}

func adminUserCrews(ctx context.Context, nk runtime.NakamaModule, userID string) ([]AdminUserCrew, error) {
	out := []AdminUserCrew{}
	cursor := ""
	for page := 0; page < adminUserMaxCrewPages; page++ {
		groups, next, err := nk.UserGroupsList(ctx, userID, 100, nil, cursor)
		if err != nil {
			return nil, err
		}
		for _, ug := range groups {
			g := ug.GetGroup()
			if g == nil {
				continue
			}
			out = append(out, AdminUserCrew{
				ID: g.GetId(), Name: g.GetName(), Description: g.GetDescription(), Members: int(g.GetEdgeCount()),
				Open: g.GetOpen().GetValue(), Created: protoTime(g.GetCreateTime()), Role: adminRoleName(ug.GetState().GetValue()),
			})
		}
		if next == "" {
			break
		}
		cursor = next
	}
	return out, nil
}

// adminRoleName names the state of a group edge.
func adminRoleName(state int32) string {
	switch state {
	case 0:
		return "owner"
	case 1:
		return "admin"
	case 2:
		return "member"
	case 3:
		return "requested"
	default:
		return "banned"
	}
}

// ---------------------------------------------------------------------------
// Crews
// ---------------------------------------------------------------------------

const (
	adminCrewMatch = `disable_time = $1
		AND position(lower($2::text) IN lower(name || ' ' || id::text)) > 0`

	// The state of an open group is 0.
	adminCrewSelect = `
		SELECT id, name, COALESCE(description, ''), creator_id, metadata, edge_count, max_count, state = 0, create_time
		FROM groups
		WHERE `
)

func adminCrewsPage(ctx context.Context, db *sql.DB, req adminListRequest, order string) (*AdminCrews, error) {
	out := &AdminCrews{}
	err := db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE state = 0) FROM groups WHERE `+adminCrewMatch,
		notDisabled, req.Query).Scan(&out.Total, &out.OpenTotal)
	if err != nil {
		return nil, err
	}
	out.Crews, err = adminCrewRows(ctx, db, adminCrewSelect+adminCrewMatch+`
		ORDER BY `+order+`
		LIMIT $3 OFFSET $4`, notDisabled, req.Query, req.PageSize, req.offset())
	return out, err
}

func adminCrewsByID(ctx context.Context, db *sql.DB, ids []string) (*AdminCrews, error) {
	out := &AdminCrews{Crews: []AdminCrew{}}
	if len(ids) == 0 {
		return out, nil
	}
	// The ids are checked, so the text is a valid array of ids.
	crews, err := adminCrewRows(ctx, db, adminCrewSelect+`disable_time = $1 AND id = ANY($2::uuid[])
		ORDER BY id`, notDisabled, "{"+strings.Join(ids, ",")+"}")
	if err != nil {
		return nil, err
	}
	out.Crews, out.Total = crews, len(crews)
	for _, c := range crews {
		if c.Open {
			out.OpenTotal++
		}
	}
	return out, nil
}

func adminCrewRows(ctx context.Context, db *sql.DB, query string, args ...any) ([]AdminCrew, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	crews := []AdminCrew{}
	for rows.Next() {
		var c AdminCrew
		var created time.Time
		if err := rows.Scan(&c.ID, &c.Name, &c.Description, &c.CreatorID, &c.Metadata, &c.Members, &c.MaxMembers, &c.Open, &created); err != nil {
			return nil, err
		}
		c.Created = adminTime(created)
		crews = append(crews, c)
	}
	return crews, rows.Err()
}
