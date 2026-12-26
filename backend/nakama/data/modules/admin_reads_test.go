package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The four read RPCs of the admin Worker (admin_reads.go). The SQL itself runs
// against a real database in the e2e test of the admin Worker. Here a scripted
// database gives the rows, so a test sees the statement and its values.

// ---------------------------------------------------------------------------
// A database that answers from a script
// ---------------------------------------------------------------------------

type scriptedStatement struct {
	query string
	args  []driver.Value
}

// scriptedDB answers a statement with the rows of the first script whose text
// is in the statement. It keeps every statement it got.
type scriptedDB struct {
	mu      sync.Mutex
	scripts []scriptedRows
	got     []scriptedStatement
	err     error
}

type scriptedRows struct {
	match   string
	columns int
	rows    [][]driver.Value
}

func (d *scriptedDB) open(t *testing.T) *sql.DB {
	t.Helper()
	db := sql.OpenDB(d)
	t.Cleanup(func() { db.Close() })
	return db
}

func (d *scriptedDB) Connect(context.Context) (driver.Conn, error) { return scriptedConn{d}, nil }
func (d *scriptedDB) Driver() driver.Driver                        { return scriptedDriver{d} }

type scriptedDriver struct{ db *scriptedDB }

func (d scriptedDriver) Open(string) (driver.Conn, error) { return scriptedConn{d.db}, nil }

type scriptedConn struct{ db *scriptedDB }

func (c scriptedConn) Prepare(q string) (driver.Stmt, error) { return scriptedStmt{c.db, q}, nil }
func (c scriptedConn) Close() error                          { return nil }
func (c scriptedConn) Begin() (driver.Tx, error)             { return nil, driver.ErrSkip }

type scriptedStmt struct {
	db    *scriptedDB
	query string
}

func (s scriptedStmt) Close() error  { return nil }
func (s scriptedStmt) NumInput() int { return -1 }
func (s scriptedStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("a read RPC ran a statement that writes")
}
func (s scriptedStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.got = append(s.db.got, scriptedStatement{s.query, append([]driver.Value(nil), args...)})
	if s.db.err != nil {
		return nil, s.db.err
	}
	for _, script := range s.db.scripts {
		if strings.Contains(s.query, script.match) {
			return &scriptedCursor{script: script}, nil
		}
	}
	return nil, errors.New("no script for the statement: " + s.query)
}

type scriptedCursor struct {
	script scriptedRows
	next   int
}

func (c *scriptedCursor) Columns() []string { return make([]string, c.script.columns) }
func (c *scriptedCursor) Close() error      { return nil }
func (c *scriptedCursor) Next(dest []driver.Value) error {
	if c.next >= len(c.script.rows) {
		return io.EOF
	}
	copy(dest, c.script.rows[c.next])
	c.next++
	return nil
}

// ---------------------------------------------------------------------------
// The four RPCs together
// ---------------------------------------------------------------------------

const (
	readUserA = "aaaaaaaa-0000-4000-8000-000000000001"
	readUserB = "bbbbbbbb-0000-4000-8000-000000000002"
	readCrewA = "cccccccc-0000-4000-8000-000000000003"
	readCrewB = "dddddddd-0000-4000-8000-000000000004"
)

var readMadeAt = time.Date(2026, 12, 24, 18, 30, 0, 123456789, time.UTC)

var adminReadRPCs = []struct {
	id      string
	fn      rpcHandler
	payload string
}{
	{"admin_users", AdminUsersRPC, `{}`},
	{"admin_user", AdminUserRPC, `{"user_id":"` + readUserA + `"}`},
	{"admin_crews", AdminCrewsRPC, `{}`},
	{"admin_crew_records", AdminCrewRecordsRPC, `{"collection":"crew_events"}`},
}

func TestAdminReads_AreForServersOnly(t *testing.T) {
	setServerSecretT(t, testServerSecret)
	for _, rpc := range adminReadRPCs {
		db := &scriptedDB{}
		nk := &recordsNk{fakeGuestNk: newFakeGuestNk()}
		sqlDB := db.open(t)
		for name, ctx := range map[string]context.Context{
			"no header":    serverCallCtx(nil),
			"wrong header": serverSecretCtx("wrong-value"),
			"a client session with the header": context.WithValue(
				serverSecretCtx(testServerSecret), runtime.RUNTIME_CTX_USER_ID, readUserA),
		} {
			out, err := rpc.fn(ctx, testLogger(), sqlDB, nk, rpc.payload)
			if errCode(err) != 7 || out != "" {
				t.Errorf("%s with %s: %q, %v, want PERMISSION_DENIED and no data", rpc.id, name, out, err)
			}
		}
		if len(db.got) != 0 || nk.lists != 0 {
			t.Errorf("%s read data for a refused call: %d statements, %d lists", rpc.id, len(db.got), nk.lists)
		}
	}
}

func TestAdminReads_ABadPayloadIsAnError(t *testing.T) {
	unsetServerSecretT(t)
	long := strings.Repeat("a", adminReadMaxQuery+1)
	ids := make([]string, adminReadMaxPage+1)
	for i := range ids {
		ids[i] = readCrewA
	}
	many, _ := json.Marshal(map[string]any{"crew_ids": ids})
	for _, c := range []struct {
		id      string
		fn      rpcHandler
		payload string
	}{
		{"admin_users", AdminUsersRPC, `not json`},
		{"admin_users", AdminUsersRPC, `{"sort":"email"}`},
		{"admin_users", AdminUsersRPC, `{"sort":"members"}`},
		{"admin_users", AdminUsersRPC, `{"query":"` + long + `"}`},
		{"admin_users", AdminUsersRPC, `{"query":"a\u0000b"}`},
		{"admin_user", AdminUserRPC, `not json`},
		{"admin_user", AdminUserRPC, `{}`},
		{"admin_user", AdminUserRPC, `{"user_id":"probe"}`},
		{"admin_crews", AdminCrewsRPC, `not json`},
		{"admin_crews", AdminCrewsRPC, `{"sort":"secret"}`},
		{"admin_crews", AdminCrewsRPC, `{"crew_ids":["probe"]}`},
		{"admin_crews", AdminCrewsRPC, string(many)},
		{"admin_crew_records", AdminCrewRecordsRPC, `not json`},
		{"admin_crew_records", AdminCrewRecordsRPC, `{}`},
		{"admin_crew_records", AdminCrewRecordsRPC, `{"collection":"push_tokens"}`},
		{"admin_crew_records", AdminCrewRecordsRPC, `{"collection":"crew_events "}`},
	} {
		db := &scriptedDB{}
		nk := &recordsNk{fakeGuestNk: newFakeGuestNk()}
		out, err := c.fn(serverCallCtx(nil), testLogger(), db.open(t), nk, c.payload)
		if errCode(err) != 3 || out != "" {
			t.Errorf("%s %.60s: %q, %v, want INVALID_ARGUMENT", c.id, c.payload, out, err)
		}
		if len(db.got) != 0 || nk.lists != 0 {
			t.Errorf("%s %.60s: read data for a bad payload", c.id, c.payload)
		}
	}
}

func TestAdminReads_ADatabaseErrorSaysNothingOfTheDatabase(t *testing.T) {
	unsetServerSecretT(t)
	for _, c := range []struct {
		id string
		fn rpcHandler
	}{{"admin_users", AdminUsersRPC}, {"admin_crews", AdminCrewsRPC}} {
		db := &scriptedDB{err: errors.New("relation secret_table does not exist")}
		_, err := c.fn(serverCallCtx(nil), testLogger(), db.open(t), newFakeGuestNk(), `{}`)
		if errCode(err) != 13 || strings.Contains(err.Error(), "secret_table") {
			t.Errorf("%s: %v, want INTERNAL with no text of the database", c.id, err)
		}
	}
}

func readRPC[T any](t *testing.T, fn rpcHandler, db *sql.DB, nk runtime.NakamaModule, payload string) T {
	t.Helper()
	out, err := fn(serverCallCtx(nil), testLogger(), db, nk, payload)
	if err != nil {
		t.Fatalf("%s: %v", payload, err)
	}
	var v T
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	return v
}

// ---------------------------------------------------------------------------
// admin_users
// ---------------------------------------------------------------------------

func usersDB() *scriptedDB {
	return &scriptedDB{scripts: []scriptedRows{
		{match: "SELECT COUNT(*)", columns: 1, rows: [][]driver.Value{{int64(41)}}},
		{match: "FROM users", columns: 7, rows: [][]driver.Value{
			{readUserB, "newest", "Newest One", "/avatars/b", int64(3), readMadeAt, true},
			{readUserA, "older", "", "", int64(0), readMadeAt.Add(-time.Hour), false},
		}},
	}}
}

func TestAdminUsers_GivesOnePageAndTheTotal(t *testing.T) {
	unsetServerSecretT(t)
	db := usersDB()
	nk := newFakeGuestNk()
	nk.users[readUserB] = &api.User{Id: readUserB, Online: true}
	nk.users[readUserA] = &api.User{Id: readUserA}

	got := readRPC[AdminUsers](t, AdminUsersRPC, db.open(t), nk, `{"query":"  One ","sort":"name","page":3,"page_size":2}`)
	want := AdminUsers{Total: 41, Users: []AdminUserRow{
		{ID: readUserB, Username: "newest", DisplayName: "Newest One", AvatarURL: "/avatars/b", Online: true, Friends: 3, Created: "2026-12-24T18:30:00Z", Banned: true},
		{ID: readUserA, Username: "older", Created: "2026-12-24T17:30:00Z"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}

	for _, s := range db.got {
		if s.args[0] != systemUserID || s.args[1] != "One" {
			t.Errorf("the statement got %v, want the system user and the trimmed query first", s.args)
		}
		if strings.Contains(s.query, "One") {
			t.Errorf("the query text is in the statement: %s", s.query)
		}
	}
	page := db.got[len(db.got)-1]
	if !reflect.DeepEqual(page.args[2:], []driver.Value{int64(2), int64(4)}) {
		t.Errorf("limit and offset = %v, want 2 and 4", page.args[2:])
	}
	if !strings.Contains(page.query, "ORDER BY "+adminUserSorts["name"]) {
		t.Errorf("the page is not sorted by name: %s", page.query)
	}
}

func TestAdminUsers_TheDefaultsAndTheLimits(t *testing.T) {
	unsetServerSecretT(t)
	for payload, want := range map[string][]driver.Value{
		"":                             {int64(50), int64(0)},
		`{}`:                           {int64(50), int64(0)},
		`{"page":-4,"page_size":-1}`:   {int64(50), int64(0)},
		`{"page":2,"page_size":5000}`:  {int64(100), int64(100)},
		`{"page":9223372036854775807}`: {int64(50), int64((adminReadMaxPageNumber - 1) * 50)},
	} {
		db := usersDB()
		readRPC[AdminUsers](t, AdminUsersRPC, db.open(t), newFakeGuestNk(), payload)
		page := db.got[len(db.got)-1]
		if !reflect.DeepEqual(page.args[2:], want) {
			t.Errorf("%q: limit and offset = %v, want %v", payload, page.args[2:], want)
		}
		if !strings.Contains(page.query, "ORDER BY "+adminUserSorts["newest"]) {
			t.Errorf("%q: not the newest first: %s", payload, page.query)
		}
	}
}

func TestAdminUsers_NoUserIsAnEmptyList(t *testing.T) {
	unsetServerSecretT(t)
	db := &scriptedDB{scripts: []scriptedRows{
		{match: "SELECT COUNT(*)", columns: 1, rows: [][]driver.Value{{int64(0)}}},
		{match: "FROM users", columns: 7},
	}}
	out, err := AdminUsersRPC(serverCallCtx(nil), testLogger(), db.open(t), newFakeGuestNk(), `{"query":"nobody"}`)
	if err != nil || out != `{"users":[],"total":0}` {
		t.Fatalf("got %q, %v", out, err)
	}
}

// ---------------------------------------------------------------------------
// admin_user
// ---------------------------------------------------------------------------

type accountNk struct {
	*fakeGuestNk
	account *api.Account
	crews   [][]*api.UserGroupList_UserGroup
	err     error
}

func (n *accountNk) AccountsGetId(_ context.Context, ids, _ []string) ([]*api.Account, error) {
	if n.err != nil {
		return nil, n.err
	}
	if n.account != nil && len(ids) == 1 && ids[0] == n.account.User.Id {
		return []*api.Account{n.account}, nil
	}
	return nil, nil
}

func (n *accountNk) UserGroupsList(_ context.Context, _ string, limit int, state *int, cursor string) ([]*api.UserGroupList_UserGroup, string, error) {
	if limit != 100 || state != nil {
		return nil, "", errors.New("want every state, 100 at a time")
	}
	page := len(cursor)
	if page >= len(n.crews) {
		return nil, "", nil
	}
	next := ""
	if page+1 < len(n.crews) {
		next = strings.Repeat("x", page+1)
	}
	return n.crews[page], next, nil
}

func userCrew(id, name string, state int32) *api.UserGroupList_UserGroup {
	return &api.UserGroupList_UserGroup{
		Group: &api.Group{Id: id, Name: name, EdgeCount: 4, Open: wrapperspb.Bool(true), CreateTime: timestamppb.New(readMadeAt)},
		State: wrapperspb.Int32(state),
	}
}

func TestAdminUser_GivesTheAccountAndItsCrews(t *testing.T) {
	unsetServerSecretT(t)
	nk := &accountNk{fakeGuestNk: newFakeGuestNk(), account: &api.Account{
		User: &api.User{
			Id: readUserA, Username: "gamer", DisplayName: "A Gamer", AvatarUrl: "/avatars/a", Online: true, EdgeCount: 2,
			GoogleId: "google-subject", SteamId: "7656", Timezone: "Europe/Stockholm", Location: "here", Metadata: `{"a":1}`,
			CreateTime: timestamppb.New(readMadeAt), UpdateTime: timestamppb.New(readMadeAt.Add(time.Minute)),
		},
		Email: "gamer@example.com", CustomId: "discord:1", Wallet: "{}", Devices: []*api.AccountDevice{{Id: "0f8fad5b-d9cb-469f-a165-70867728950e"}},
	}, crews: [][]*api.UserGroupList_UserGroup{
		{userCrew(readCrewA, "Night Owls", 0), userCrew("crew-1", "a", 1)},
		{userCrew("crew-2", "m", 2), userCrew("crew-3", "r", 3), userCrew("crew-4", "b", 4)},
	}}

	got := readRPC[AdminUserRead](t, AdminUserRPC, nil, nk, `{"user_id":"`+readUserA+`"}`)
	want := AdminAccount{
		AdminUserRow: AdminUserRow{ID: readUserA, Username: "gamer", DisplayName: "A Gamer", AvatarURL: "/avatars/a", Online: true, Friends: 2, Created: "2026-12-24T18:30:00Z"},
		Updated:      "2026-12-24T18:31:00Z", Location: "here", Timezone: "Europe/Stockholm", Metadata: `{"a":1}`,
		Email: "gamer@example.com", CustomID: "discord:1", Wallet: "{}",
		Devices: []AdminDevice{{Starts: "0f8fad5b", Length: 36}}, Providers: []string{"steam", "google"},
	}
	if !reflect.DeepEqual(got.Account, want) {
		t.Fatalf("account\ngot  %+v\nwant %+v", got.Account, want)
	}
	var roles []string
	for _, c := range got.Crews {
		roles = append(roles, c.Role)
	}
	if !reflect.DeepEqual(roles, []string{"owner", "admin", "member", "requested", "banned"}) {
		t.Fatalf("roles over two pages = %v", roles)
	}
	if first := got.Crews[0]; first.ID != readCrewA || first.Name != "Night Owls" || first.Members != 4 || !first.Open || first.Created != "2026-12-24T18:30:00Z" {
		t.Fatalf("first crew = %+v", first)
	}
}

// The ids that the sign-in providers give a person stay in Nakama: the admin
// page shows only which provider it is.
func TestAdminUser_GivesNoProviderID(t *testing.T) {
	unsetServerSecretT(t)
	nk := &accountNk{fakeGuestNk: newFakeGuestNk(), account: &api.Account{User: &api.User{Id: readUserA, GoogleId: "google-subject-77"}}}
	out, err := AdminUserRPC(serverCallCtx(nil), testLogger(), nil, nk, `{"user_id":"`+readUserA+`"}`)
	if err != nil || strings.Contains(out, "google-subject-77") || !strings.Contains(out, `"providers":["google"]`) {
		t.Fatalf("got %q, %v", out, err)
	}
	if !strings.Contains(out, `"devices":[]`) || !strings.Contains(out, `"crews":[]`) {
		t.Fatalf("an empty list is not a list: %q", out)
	}
}

// A device id is a credential, so the answer has only enough of it to tell one
// kind of id from another.
func TestAdminUser_GivesNoWholeDeviceID(t *testing.T) {
	unsetServerSecretT(t)
	for id, want := range map[string]AdminDevice{
		"0f8fad5b-d9cb-469f-a165-70867728950e": {Starts: "0f8fad5b", Length: 36},
		"canary-1234567":                       {Starts: "canary-", Length: 14},
		"0123456789":                           {Starts: "01234", Length: 10},
		"åäöåäöåäöå":                           {Starts: "åäöåä", Length: 10},
		"x":                                    {Starts: "", Length: 1},
	} {
		nk := &accountNk{fakeGuestNk: newFakeGuestNk(), account: &api.Account{
			User: &api.User{Id: readUserA}, Devices: []*api.AccountDevice{{Id: id}},
		}}
		out, err := AdminUserRPC(serverCallCtx(nil), testLogger(), nil, nk, `{"user_id":"`+readUserA+`"}`)
		if err != nil || strings.Contains(out, id) && len(id) > 1 {
			t.Fatalf("%q: got %q, %v", id, out, err)
		}
		var got AdminUserRead
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Account.Devices, []AdminDevice{want}) {
			t.Errorf("%q: got %+v, want %+v", id, got.Account.Devices, want)
		}
	}
}

func TestAdminUser_AnUnknownUserIsNotFound(t *testing.T) {
	unsetServerSecretT(t)
	nk := &accountNk{fakeGuestNk: newFakeGuestNk()}
	if _, err := AdminUserRPC(serverCallCtx(nil), testLogger(), nil, nk, `{"user_id":"`+readUserB+`"}`); errCode(err) != 5 {
		t.Fatalf("got %v, want NOT_FOUND", err)
	}
	nk.err = errors.New("connection lost")
	if _, err := AdminUserRPC(serverCallCtx(nil), testLogger(), nil, nk, `{"user_id":"`+readUserB+`"}`); errCode(err) != 13 {
		t.Fatalf("got %v, want INTERNAL", err)
	}
}

// ---------------------------------------------------------------------------
// admin_crews
// ---------------------------------------------------------------------------

func crewsDB() *scriptedDB {
	return &scriptedDB{scripts: []scriptedRows{
		{match: "SELECT COUNT(*)", columns: 2, rows: [][]driver.Value{{int64(7), int64(5)}}},
		{match: "FROM groups", columns: 9, rows: [][]driver.Value{
			{readCrewB, "Night Owls", "late", readUserA, `{"invite_policy":"all"}`, int64(4), int64(100), true, readMadeAt},
		}},
	}}
}

func TestAdminCrews_GivesOnePageAndTheTotals(t *testing.T) {
	unsetServerSecretT(t)
	db := crewsDB()
	got := readRPC[AdminCrews](t, AdminCrewsRPC, db.open(t), newFakeGuestNk(), `{"query":"owl","sort":"members","page":2,"page_size":10}`)
	want := AdminCrews{Total: 7, OpenTotal: 5, Crews: []AdminCrew{{
		ID: readCrewB, Name: "Night Owls", Description: "late", CreatorID: readUserA, Metadata: `{"invite_policy":"all"}`,
		Members: 4, MaxMembers: 100, Open: true, Created: "2026-12-24T18:30:00Z",
	}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	page := db.got[len(db.got)-1]
	if !reflect.DeepEqual(page.args, []driver.Value{notDisabled, "owl", int64(10), int64(10)}) {
		t.Errorf("values = %v", page.args)
	}
	if !strings.Contains(page.query, "ORDER BY "+adminCrewSorts["members"]) {
		t.Errorf("not sorted by members: %s", page.query)
	}
}

func TestAdminCrews_ByIDGivesOnlyThoseCrews(t *testing.T) {
	unsetServerSecretT(t)
	db := crewsDB()
	got := readRPC[AdminCrews](t, AdminCrewsRPC, db.open(t), newFakeGuestNk(), `{"crew_ids":["`+readCrewB+`","`+readCrewA+`"]}`)
	if len(db.got) != 1 || !strings.Contains(db.got[0].query, "= ANY(") {
		t.Fatalf("statements = %+v, want one read by id", db.got)
	}
	if arg, _ := db.got[0].args[1].(string); arg != "{"+readCrewB+","+readCrewA+"}" {
		t.Fatalf("ids = %v", db.got[0].args[1])
	}
	// The crew that is not there is not in the answer, and the totals count
	// what the answer holds.
	if len(got.Crews) != 1 || got.Total != 1 || got.OpenTotal != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestAdminCrews_AnEmptyIDListReadsNothing(t *testing.T) {
	unsetServerSecretT(t)
	db := crewsDB()
	out, err := AdminCrewsRPC(serverCallCtx(nil), testLogger(), db.open(t), newFakeGuestNk(), `{"crew_ids":[]}`)
	if err != nil || out != `{"crews":[],"total":0,"open_total":0}` || len(db.got) != 0 {
		t.Fatalf("got %q, %v after %d statements, want no crew and no read", out, err, len(db.got))
	}
}

// ---------------------------------------------------------------------------
// admin_crew_records
// ---------------------------------------------------------------------------

type recordsNk struct {
	*fakeGuestNk
	lists   int
	objects []*api.StorageObject
	next    string
	err     error
	call    [4]string
	limit   int
}

func (n *recordsNk) StorageList(_ context.Context, callerID, userID, collection string, limit int, cursor string) ([]*api.StorageObject, string, error) {
	n.lists++
	n.call, n.limit = [4]string{callerID, userID, collection, cursor}, limit
	return n.objects, n.next, n.err
}

func TestAdminCrewRecords_GivesOnePageOfACollection(t *testing.T) {
	unsetServerSecretT(t)
	nk := &recordsNk{fakeGuestNk: newFakeGuestNk(), next: "page-3", objects: []*api.StorageObject{{
		Collection: "crew_last_seen", Key: readCrewA, UserId: readUserA, Value: `{"seen":1}`, Version: "v1",
		PermissionRead: 1, PermissionWrite: 0,
		CreateTime: timestamppb.New(readMadeAt), UpdateTime: timestamppb.New(readMadeAt.Add(time.Minute)),
	}}}
	got := readRPC[AdminCrewRecords](t, AdminCrewRecordsRPC, nil, nk, `{"collection":"crew_last_seen","cursor":"page-2"}`)
	want := AdminCrewRecords{NextCursor: "page-3", Objects: []AdminCrewRecord{{
		Key: readCrewA, UserID: readUserA, Value: `{"seen":1}`, Version: "v1",
		CreateTime: "2026-12-24T18:30:00Z", UpdateTime: "2026-12-24T18:31:00Z",
	}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if nk.call != [4]string{"", "", "crew_last_seen", "page-2"} || nk.limit != 100 {
		t.Fatalf("listed with %v, limit %d", nk.call, nk.limit)
	}
}

func TestAdminCrewRecords_OnlyTheListedCollections(t *testing.T) {
	unsetServerSecretT(t)
	want := []string{"crew_clips", "crew_emoji", "crew_events", "crew_last_seen", "crew_profile", "crew_quests"}
	if got := adminCrewRecordNames(); !reflect.DeepEqual(got, want) {
		t.Fatalf("collections = %v, want %v", got, want)
	}
	for _, name := range want {
		nk := &recordsNk{fakeGuestNk: newFakeGuestNk()}
		out, err := AdminCrewRecordsRPC(serverCallCtx(nil), testLogger(), nil, nk, `{"collection":"`+name+`"}`)
		if err != nil || out != `{"objects":[],"next_cursor":""}` {
			t.Errorf("%s: %q, %v", name, out, err)
		}
	}
}

// Nakama has no error value for a cursor it cannot read, and the format of a
// cursor changes with its version. A caller with an old cursor must be able to
// tell that from a failure, so it can start again.
func TestAdminCrewRecords_ABadCursorIsAnInvalidArgument(t *testing.T) {
	unsetServerSecretT(t)
	nk := &recordsNk{fakeGuestNk: newFakeGuestNk(), err: errors.New("malformed cursor was used")}
	if _, err := AdminCrewRecordsRPC(serverCallCtx(nil), testLogger(), nil, nk, `{"collection":"crew_events","cursor":"old"}`); errCode(err) != 3 {
		t.Fatalf("a bad cursor: %v, want INVALID_ARGUMENT", err)
	}
	if _, err := AdminCrewRecordsRPC(serverCallCtx(nil), testLogger(), nil, nk, `{"collection":"crew_events"}`); errCode(err) != 13 {
		t.Fatalf("no cursor: %v, want INTERNAL", err)
	}
	nk.err = errors.New("connection lost")
	if _, err := AdminCrewRecordsRPC(serverCallCtx(nil), testLogger(), nil, nk, `{"collection":"crew_events","cursor":"ok"}`); errCode(err) != 13 {
		t.Fatalf("a lost connection: %v, want INTERNAL", err)
	}
}

// ---------------------------------------------------------------------------
// Read only
// ---------------------------------------------------------------------------

// The four RPCs only read. The source has no statement and no call that
// changes data.
func TestAdminReads_TheSourceOnlyReads(t *testing.T) {
	src, err := os.ReadFile("admin_reads.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"INSERT ", "UPDATE ", "DELETE ", "ExecContext", "StorageWrite", "StorageDelete", "AccountUpdateId", "AccountDeleteId", "GroupUpdate", "GroupDelete"} {
		if strings.Contains(string(src), word) {
			t.Errorf("admin_reads.go has %q", word)
		}
	}
}
