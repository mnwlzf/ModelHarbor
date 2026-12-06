package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// deleteTestServer builds a server whose Store and guards a test can inspect
// directly; handler() in server_test.go hides the Server value.
func deleteTestServer(t *testing.T) (http.Handler, *Server, *persistence.Store) {
	t.Helper()
	vault, err := secure.New(bytes.Repeat([]byte{9}, 32))
	require.NoError(t, err)
	store, err := persistence.Open(filepath.Join(t.TempDir(), "delete-guard.db"), vault)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	s := &Server{Store: store, TokenHash: secure.Hash("test-admin-token"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return s.Handler(), s, store
}

// gateEntries reports how many "sync + confirm billing" gates the process tracks.
func gateEntries() int {
	syncConfirmGates.mu.Lock()
	defer syncConfirmGates.mu.Unlock()
	return len(syncConfirmGates.gates)
}

// A delete used to take only s.syncing, so it could slip into the window between a
// sync and its billing confirmation, and the confirmation then wrote evidence onto
// an account (and keys) that no longer existed. Holding the pair gate must turn the
// delete into the same 409 as a running sync, without removing the account, and
// releasing the gate must let the same request succeed.
func TestDeleteAccountRefusedWhileSyncConfirmPairHeld(t *testing.T) {
	h, _, store := deleteTestServer(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "busy", Enabled: true}, "management-secret")
	require.NoError(t, err)
	before := gateEntries()

	release, err := lockSyncConfirm(ctx, store, account)
	require.NoError(t, err)

	w := request(h, http.MethodDelete, "/api/v1/admin/accounts/"+itoa(account), "", true)
	require.EqualValues(t, http.StatusConflict, w.Code, "delete during sync+confirm=%d %s", w.Code, w.Body.String())
	require.True(t, containsCode(w.Body.Bytes(), "busy"), "body=%s", w.Body.String())
	require.Contains(t, w.Body.String(), "确认计费", "the 409 must name the confirmation window: %s", w.Body.String())
	accounts, err := store.Accounts(ctx, site)
	require.NoError(t, err)
	require.Len(t, accounts, 1, "a refused delete removed the account")
	require.EqualValues(t, before+1, gateEntries(), "a refused delete leaked a gate reference")

	release()
	require.EqualValues(t, before, gateEntries(), "the released gate was not removed from the map")

	w = request(h, http.MethodDelete, "/api/v1/admin/accounts/"+itoa(account), "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "delete after release=%d %s", w.Code, w.Body.String())
	accounts, err = store.Accounts(ctx, site)
	require.NoError(t, err)
	require.Empty(t, accounts, "the delete did not remove the account")
	require.EqualValues(t, before, gateEntries(), "the successful delete leaked a gate entry")
}

// The second layer still matters: a single or background SyncManagement owns only
// s.syncing (it cannot take the gate, syncAccounts already holds it when it calls
// in). A delete must be refused there too, and must not keep a gate behind.
func TestDeleteAccountRefusedWhilePlainSyncRunning(t *testing.T) {
	h, s, store := deleteTestServer(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "syncing", Enabled: true}, "management-secret")
	require.NoError(t, err)
	before := gateEntries()

	_, loaded := s.syncing.LoadOrStore(account, true)
	require.False(t, loaded)
	w := request(h, http.MethodDelete, "/api/v1/admin/accounts/"+itoa(account), "", true)
	require.EqualValues(t, http.StatusConflict, w.Code, "delete during a plain sync=%d %s", w.Code, w.Body.String())
	require.True(t, containsCode(w.Body.Bytes(), "busy"), "body=%s", w.Body.String())
	accounts, err := store.Accounts(ctx, site)
	require.NoError(t, err)
	require.Len(t, accounts, 1, "a refused delete removed the account")
	require.EqualValues(t, before, gateEntries(), "the refused delete kept a gate entry")

	s.syncing.Delete(account)
	w = request(h, http.MethodDelete, "/api/v1/admin/accounts/"+itoa(account), "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "delete after the sync finished=%d %s", w.Code, w.Body.String())
	require.EqualValues(t, before, gateEntries(), "the successful delete leaked a gate entry")
}

// A site delete holds the pair gate of every account. If one account is busy, the
// whole request must be refused, nothing may be deleted, and every gate taken before
// the busy account must be released again — a partial hold would both leak entries
// and block accounts it never deleted.
func TestDeleteSiteRefusesWholeSiteWhenOneAccountBusy(t *testing.T) {
	h, s, store := deleteTestServer(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	ids := make([]int64, 0, 3)
	for _, name := range []string{"a", "b", "c"} {
		account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: name, Enabled: true}, "management-secret")
		require.NoError(t, err)
		ids = append(ids, account)
	}
	before := gateEntries()
	// The middle account is in the middle of its sync+confirm pair.
	release, err := lockSyncConfirm(ctx, store, ids[1])
	require.NoError(t, err)

	w := request(h, http.MethodDelete, "/api/v1/admin/sites/"+itoa(site), "", true)
	require.EqualValues(t, http.StatusConflict, w.Code, "site delete while one pair is held=%d %s", w.Code, w.Body.String())
	require.True(t, containsCode(w.Body.Bytes(), "busy"), "body=%s", w.Body.String())
	require.Contains(t, w.Body.String(), "确认计费", "the 409 must name the confirmation window: %s", w.Body.String())

	accounts, err := store.Accounts(ctx, site)
	require.NoError(t, err)
	require.Len(t, accounts, 3, "a refused site delete removed accounts")
	// Only the test's own reference to ids[1] may remain; the gate of ids[0] was
	// taken before the busy account and had to be released again.
	require.EqualValues(t, before+1, gateEntries(), "the refused site delete leaked a gate entry")
	for _, id := range ids {
		_, held := s.syncing.Load(id)
		require.False(t, held, "the refused site delete kept account %d in s.syncing", id)
	}

	release()
	require.EqualValues(t, before, gateEntries(), "the released gate was not removed from the map")
	w = request(h, http.MethodDelete, "/api/v1/admin/sites/"+itoa(site), "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "site delete after release=%d %s", w.Code, w.Body.String())
	accounts, err = store.Accounts(ctx, site)
	require.NoError(t, err)
	require.Empty(t, accounts, "the site delete left accounts behind")
	require.EqualValues(t, before, gateEntries(), "the successful site delete leaked a gate entry")
}

// tryLockSyncConfirm is the non-blocking half of the pair gate. A failed attempt must
// return immediately, must not disturb the holder, and must drop its own reference so
// the map entry disappears with the last holder.
func TestTryLockSyncConfirmIsNonBlockingAndLeavesNoReference(t *testing.T) {
	_, _, store := deleteTestServer(t)
	ctx := context.Background()
	before := gateEntries()

	release, err := lockSyncConfirm(ctx, store, 3)
	require.NoError(t, err)
	require.EqualValues(t, before+1, gateEntries())

	start := time.Now()
	tryRelease, ok := tryLockSyncConfirm(store, 3)
	require.False(t, ok, "a held gate was acquired twice")
	require.Nil(t, tryRelease)
	require.Less(t, time.Since(start), time.Second, "the try form waited instead of reporting busy")
	require.EqualValues(t, before+1, gateEntries(), "the failed try kept a reference")

	release()
	require.EqualValues(t, before, gateEntries(), "the released gate was not removed from the map")

	tryRelease, ok = tryLockSyncConfirm(store, 3)
	require.True(t, ok)
	tryRelease()
	require.EqualValues(t, before, gateEntries(), "the successful try leaked a gate entry")
}

// The delete path and syncAccounts take the same two layers in the same order
// (gate -> s.syncing). A wrong order deadlocks the two against each other, so run
// them concurrently and fail fast instead of hanging the suite.
func TestDeleteAccountAndSyncAccountsDoNotDeadlock(t *testing.T) {
	upstream, _ := syncUpstream(t)
	h, s, store := deleteTestServer(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	require.NoError(t, err)
	before := gateEntries()

	const rounds = 5
	ids := make([]int64, 0, rounds)
	for round := 0; round < rounds; round++ {
		account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: fmt.Sprintf("a%d", round), Enabled: true}, "management-secret")
		require.NoError(t, err)
		ids = append(ids, account)

		start := make(chan struct{})
		syncDone := make(chan []syncOutcome, 1)
		deleteDone := make(chan *httptest.ResponseRecorder, 1)
		go func(id int64) {
			<-start
			syncDone <- s.syncAccounts(ctx, []accountRef{{ID: id, Name: "a"}}, true)
		}(account)
		go func(id int64) {
			<-start
			deleteDone <- request(h, http.MethodDelete, "/api/v1/admin/accounts/"+itoa(id), "", true)
		}(account)
		close(start)

		deadline := time.After(5 * time.Second)
		var w *httptest.ResponseRecorder
		var outcomes []syncOutcome
		for syncDone != nil || deleteDone != nil {
			select {
			case outcomes = <-syncDone:
				syncDone = nil
			case w = <-deleteDone:
				deleteDone = nil
			case <-deadline:
				t.Fatalf("round %d: sync and delete did not finish within 5s (deadlock between the pair gate and s.syncing)", round)
			}
		}
		// Either the delete won or it found the pair busy: both are a definite
		// answer, and neither may leave the sync without its single outcome.
		require.Contains(t, []int{http.StatusOK, http.StatusConflict}, w.Code, "round %d: delete=%d %s", round, w.Code, w.Body.String())
		require.Len(t, outcomes, 1, "round %d: outcomes=%+v", round, outcomes)
	}

	require.EqualValues(t, before, gateEntries(), "concurrent sync and delete leaked gate entries")
	for _, id := range ids {
		_, held := s.syncing.Load(id)
		require.False(t, held, "concurrent sync and delete left account %d in s.syncing", id)
	}
}
