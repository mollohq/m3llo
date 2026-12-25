package main

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// fakeGuestNk is an in-memory runtime.NakamaModule for the guest RPC tests. It
// implements only the storage, group and user reads that the guest RPCs use.
// A call to any other method panics on the nil embedded interface, so a test
// shows at once when an RPC starts to use a new part of the module.
type fakeGuestNk struct {
	runtime.NakamaModule

	mu      sync.Mutex
	storage map[string]string // collection/key/userID -> JSON value
	groups  map[string]*api.Group
	members map[string][]*api.GroupUserList_GroupUser // groupID -> members
	users   map[string]*api.User
	// perms records the last write permissions per storage key: read, write.
	perms map[string][2]int
	// reads counts the storage reads per collection.
	reads map[string]int
	// failReads makes a read of this collection fail.
	failReads string
	// failWrites makes a write of this collection fail.
	failWrites string
	// failMembers makes GroupUsersList fail.
	failMembers bool
	// userReads counts the calls of UsersGetId.
	userReads int
	// banned holds the accounts with a ban (a disable time in Nakama).
	banned map[string]bool
	// memberPage, when above zero, is the size of the first page of
	// GroupUsersList. A longer list is cut there and gets a cursor.
	memberPage int
}

func newFakeGuestNk() *fakeGuestNk {
	return &fakeGuestNk{
		storage: make(map[string]string),
		groups:  make(map[string]*api.Group),
		members: make(map[string][]*api.GroupUserList_GroupUser),
		users:   make(map[string]*api.User),
		perms:   make(map[string][2]int),
		reads:   make(map[string]int),
		banned:  make(map[string]bool),
	}
}

func fakeStorageKey(collection, key, userID string) string {
	return collection + "/" + key + "/" + userID
}

// put stores v as JSON under collection/key/userID.
func (f *fakeGuestNk) put(collection, key, userID string, v interface{}) {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	f.mu.Lock()
	f.storage[fakeStorageKey(collection, key, userID)] = string(data)
	f.mu.Unlock()
}

// addMember adds a user to a crew and to the user table.
func (f *fakeGuestNk) addMember(crewID, userID, displayName string) {
	u := &api.User{Id: userID, Username: displayName, DisplayName: displayName}
	f.users[userID] = u
	f.members[crewID] = append(f.members[crewID], &api.GroupUserList_GroupUser{User: u})
}

// addEdge adds a user to a crew with a group_edge state (invite_codes.go), so
// a test can make a join request or a banned user.
func (f *fakeGuestNk) addEdge(crewID, userID, displayName string, state int32) {
	u := &api.User{Id: userID, Username: displayName, DisplayName: displayName}
	f.users[userID] = u
	f.members[crewID] = append(f.members[crewID], &api.GroupUserList_GroupUser{User: u, State: wrapperspb.Int32(state)})
}

func (f *fakeGuestNk) StorageRead(_ context.Context, reads []*runtime.StorageRead) ([]*api.StorageObject, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*api.StorageObject
	for _, r := range reads {
		f.reads[r.Collection]++
		if f.failReads != "" && r.Collection == f.failReads {
			return nil, errors.New("storage read failed")
		}
		if v, ok := f.storage[fakeStorageKey(r.Collection, r.Key, r.UserID)]; ok {
			out = append(out, &api.StorageObject{Collection: r.Collection, Key: r.Key, UserId: r.UserID, Value: v})
		}
	}
	return out, nil
}

func (f *fakeGuestNk) StorageWrite(_ context.Context, writes []*runtime.StorageWrite) ([]*api.StorageObjectAck, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	acks := make([]*api.StorageObjectAck, 0, len(writes))
	for _, w := range writes {
		if f.failWrites != "" && w.Collection == f.failWrites {
			return nil, errors.New("storage write failed")
		}
		f.storage[fakeStorageKey(w.Collection, w.Key, w.UserID)] = w.Value
		f.perms[fakeStorageKey(w.Collection, w.Key, w.UserID)] = [2]int{w.PermissionRead, w.PermissionWrite}
		acks = append(acks, &api.StorageObjectAck{Collection: w.Collection, Key: w.Key, UserId: w.UserID})
	}
	return acks, nil
}

func (f *fakeGuestNk) GroupsGetId(_ context.Context, ids []string) ([]*api.Group, error) {
	var out []*api.Group
	for _, id := range ids {
		// Nakama rejects the whole call when one id is not a valid id.
		if id == "" {
			return nil, errors.New("each group id must be a valid id string")
		}
	}
	for _, id := range ids {
		if g, ok := f.groups[id]; ok {
			out = append(out, g)
		}
	}
	return out, nil
}

func (f *fakeGuestNk) GroupUsersList(_ context.Context, id string, _ int, _ *int, _ string) ([]*api.GroupUserList_GroupUser, string, error) {
	if f.failMembers {
		return nil, "", errors.New("member read failed")
	}
	if f.memberPage > 0 && len(f.members[id]) > f.memberPage {
		return f.members[id][:f.memberPage], "next-page", nil
	}
	return f.members[id], "", nil
}

func (f *fakeGuestNk) UsersGetId(_ context.Context, ids []string, _ []string) ([]*api.User, error) {
	f.mu.Lock()
	f.userReads++
	f.mu.Unlock()
	var out []*api.User
	for _, id := range ids {
		if u, ok := f.users[id]; ok {
			out = append(out, u)
		}
	}
	return out, nil
}

// AccountsGetId gives the known users as accounts. A banned account has a
// disable time, as Nakama gives it.
func (f *fakeGuestNk) AccountsGetId(_ context.Context, ids, _ []string) ([]*api.Account, error) {
	var out []*api.Account
	for _, id := range ids {
		if u, ok := f.users[id]; ok {
			a := &api.Account{User: u}
			if f.banned[id] {
				a.DisableTime = timestamppb.New(time.Unix(1700000000, 0))
			}
			out = append(out, a)
		}
	}
	return out, nil
}

// ctxWithUser returns a context that carries an authenticated Nakama user ID.
func ctxWithUser(userID string) context.Context {
	return context.WithValue(context.Background(), runtime.RUNTIME_CTX_USER_ID, userID)
}

// ChannelIdBuild returns a deterministic group channel id, so a background push
// flush in a guest test does not hit the nil embedded module.
func (f *fakeGuestNk) ChannelIdBuild(_ context.Context, _ string, target string, _ runtime.ChannelType) (string, error) {
	return "3." + target + "..", nil
}
