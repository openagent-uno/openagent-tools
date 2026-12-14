package central

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func timedFixtureRequest(t *testing.T, f *centralServerFixture, when time.Time) CreateRequest {
	t.Helper()
	request := fixtureCreateAttempt(t, f)
	id, err := newTimedCreateAttemptID(when)
	if err != nil {
		t.Fatal(err)
	}
	request.AttemptID = id
	return request
}

func setTimedFixtureClock(f *centralServerFixture, clock *atomic.Int64, when time.Time) {
	clock.Store(when.Unix())
	f.backend.Load().now = func() time.Time { return time.Unix(clock.Load(), 0).UTC() }
}

func TestTimedCreateIdentityStableAcrossReleases(t *testing.T) {
	attempt := CreateAttempt{
		AttemptID: "t1.AAAAAGtJ0gBYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWA",
		Recipient: Recipient{WorkspaceID: "workspace-a", SubjectID: "owner-a"},
	}
	timing := attempt.timing()
	if timing.issuedAt != 1800000000 || timing.expiresAt != 1800003600 ||
		attempt.timedConnectionID(strings.Repeat("a", 64)) != "66cdda8ebe242a08015dbbb27b8c7fda11257b8a387160c1" {
		t.Fatal("stored timed attempt would no longer resolve to its original deadline or handle")
	}
}

func TestTimedCreateLostResponseRecoveryAfterLongOutage(t *testing.T) {
	f := newCentralServerFixture(t)
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Second)
	var clock atomic.Int64
	setTimedFixtureClock(f, &clock, start)
	request := timedFixtureRequest(t, f, start)
	wanted := request.attempt().timedConnectionID(f.client.Identity.ID())
	if !isLowerHex(wanted, 48) {
		t.Fatal("timed connection handles must still fit hosted setup")
	}
	transport := f.http.Client().Transport
	lost := &Client{Origin: f.client.Origin, Identity: f.client.Identity, AllowLoopback: true,
		HTTP: &http.Client{Transport: qualificationRoundTrip(func(r *http.Request) (*http.Response, error) {
			reply, err := transport.RoundTrip(r)
			if err == nil {
				if reply.StatusCode != http.StatusCreated {
					t.Error("expected commit before loss")
				}
				_, _ = io.Copy(io.Discard, reply.Body)
				_ = reply.Body.Close()
			}
			return nil, errors.New("lost fixture response")
		})}}
	if _, err := lost.Create(ctx, request); !errors.Is(err, ErrTransport) {
		t.Fatal("expected lost response", err)
	}

	restartCreateFixture(t, f)
	future := start.Add(90 * 24 * time.Hour)
	setTimedFixtureClock(f, &clock, future)
	if err := pruneTransientState(f.vault, future); err != nil {
		t.Fatal(err)
	}
	state, err := f.vault.View()
	if err != nil || state.Extensions[request.attempt().key(f.client.Identity.ID())] != nil ||
		state.Connections[wanted].Public.Status != "connected" {
		t.Fatal("maintenance must reclaim the attempt marker and retain the active binding", err)
	}
	_, err = f.client.Create(ctx, request)
	requireCentralCode(t, err, "connection_attempt_expired")

	foreign, err := f.other.CancelCreate(ctx, request.attempt())
	if err != nil || !foreign.Canceled || foreign.ConnectionID != "" {
		t.Fatal("different signing identity learned the expired handle", err)
	}
	wrong := request.attempt()
	wrong.ContractSHA256 = createDigest([]byte("different-contract"))
	_, err = f.client.CancelCreate(ctx, wrong)
	requireCentralCode(t, err, "connection_not_admitted")

	closed, err := f.client.CancelCreate(ctx, request.attempt())
	if err != nil || !closed.Canceled || closed.ConnectionID != wanted {
		t.Fatal("long-outage cleanup missed the exact committed binding", err)
	}
	bound, err := f.client.Connection(ctx, wanted, request.Recipient)
	if err != nil || bound.Status != "disconnected" {
		t.Fatal("cleanup failed to disconnect the binding", err)
	}
	if err := pruneTransientState(f.vault, future); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Disconnect(ctx, wanted, request.Recipient); err == nil {
		t.Fatal("ordinary handle status must not manufacture a compacted receipt")
	}
	closed, err = f.client.CancelCreate(ctx, request.attempt())
	if err != nil || !closed.Canceled || closed.ConnectionID != "" {
		t.Fatal("the retired exact attempt could not be reconciled", err)
	}
	clock.Store(start.Add(time.Minute).Unix())
	_, err = f.client.Create(ctx, request)
	requireCentralCode(t, err, "connection_attempt_expired")
}

func TestTimedCancellationBeforeCreateSurvivesCompactionAndClockRollback(t *testing.T) {
	f := newCentralServerFixture(t)
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Second)
	var clock atomic.Int64
	setTimedFixtureClock(f, &clock, start)
	request := timedFixtureRequest(t, f, start)
	entered, release := make(chan struct{}), make(chan struct{})
	delayed := &Client{Origin: f.client.Origin, Identity: f.client.Identity, AllowLoopback: true,
		HTTP: &http.Client{Transport: qualificationRoundTrip(func(r *http.Request) (*http.Response, error) {
			close(entered)
			select {
			case <-release:
				return f.http.Client().Transport.RoundTrip(r)
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		})}}
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	outcome := make(chan error, 1)
	go func() {
		_, err := delayed.Create(wait, request)
		outcome <- err
	}()
	select {
	case <-entered:
	case <-wait.Done():
		t.Fatal("fixture did not start delayed creation")
	}
	result, err := f.client.CancelCreate(ctx, request.attempt())
	if err != nil || !result.Canceled || result.ConnectionID != "" {
		t.Fatal("Cancel should win against in-flight Create", err)
	}
	restartCreateFixture(t, f)
	future := start.Add(2 * timedAttemptLifetime)
	setTimedFixtureClock(f, &clock, future)
	if err := pruneTransientState(f.vault, future); err != nil {
		t.Fatal(err)
	}
	state, err := f.vault.View()
	floor, floorErr := timedCreateFloor(state)
	if err != nil || floorErr != nil || floor != request.attempt().timing().expiresAt ||
		state.Extensions[request.attempt().key(f.client.Identity.ID())] != nil {
		t.Fatal("compaction did not durably fence the removed cancellation", err, floorErr)
	}
	clock.Store(start.Add(time.Minute).Unix())
	close(release)
	requireCentralCode(t, <-outcome, "connection_attempt_expired")
	state, err = f.vault.View()
	if err != nil || len(state.Connections) != 0 {
		t.Fatal("late create made an unwanted binding", err)
	}
}

func TestTimedOldUnknownAttemptClosesWithoutTombstone(t *testing.T) {
	for _, method := range []string{"create", "cancel"} {
		t.Run(method, func(t *testing.T) {
			f := newCentralServerFixture(t)
			ctx := t.Context()
			start := time.Now().UTC().Truncate(time.Second)
			var clock atomic.Int64
			setTimedFixtureClock(f, &clock, start.Add(12*time.Hour))
			request := timedFixtureRequest(t, f, start)
			if method == "create" {
				_, err := f.client.Create(ctx, request)
				requireCentralCode(t, err, "connection_attempt_expired")
			} else {
				result, err := f.client.CancelCreate(ctx, request.attempt())
				if err != nil || !result.Canceled || result.ConnectionID != "" {
					t.Fatal("late cancellation had no definitive fence", err)
				}
			}
			restartCreateFixture(t, f)
			setTimedFixtureClock(f, &clock, start.Add(time.Minute))
			_, err := f.client.Create(ctx, request)
			requireCentralCode(t, err, "connection_attempt_expired")
			state, err := f.vault.View()
			if err != nil || len(state.Connections) != 0 || len(state.Extensions) != 1 {
				t.Fatal("late closure must need only the shared durable floor", err)
			}
		})
	}
}

func TestTimedCreateCapacityRenewsWithoutTouchingLegacy(t *testing.T) {
	f := newCentralServerFixture(t)
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Second)
	var clock atomic.Int64
	setTimedFixtureClock(f, &clock, start)

	legacy := fixtureCreateAttempt(t, f)
	baseline, err := f.client.Create(ctx, legacy)
	if err != nil {
		t.Fatal(err)
	}
	partition := createAttemptPartition(f.client.Identity.ID(), timedAttemptPrefix)
	expiry := start.Add(timedAttemptLifetime).Unix()
	if err := f.vault.Update(func(state *VaultState) error {
		for n := range maxCreateAttemptsPerInstallation {
			state.Extensions[partition+fmt.Sprintf("%064x", n)], _ = json.Marshal(createAttemptRecord{
				CatalogID: legacy.CatalogID, ContractSHA256: legacy.ContractSHA256, ExpiresAt: expiry,
			})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tooMany := timedFixtureRequest(t, f, start)
	_, err = f.client.Create(ctx, tooMany)
	requireCentralCode(t, err, "connection_attempt_capacity")
	other, err := f.other.Create(ctx, tooMany)
	if err != nil || other.Status != "connected" {
		t.Fatal("one tenant installation exhausted another partition", err)
	}

	future := start.Add(2 * timedAttemptLifetime)
	clock.Store(future.Unix())
	next := timedFixtureRequest(t, f, future)
	renewed, err := f.client.Create(ctx, next)
	if err != nil || renewed.Status != "connected" {
		t.Fatal("expired quota was not reclaimed during creation", err)
	}
	state, err := f.vault.View()
	if err != nil || len(state.Extensions) != 5 || state.Connections[baseline.ID].Public.Status != "connected" ||
		state.Connections[other.ID].Public.Status != "connected" {
		t.Fatal("reclamation changed a legacy or another installation's active grant", err)
	}
}

func TestTimedCreateRejectsFutureAttemptAndPreservesProviderReceipt(t *testing.T) {
	f := newCentralServerFixture(t)
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Second)
	var clock atomic.Int64
	setTimedFixtureClock(f, &clock, start)
	future := start.Add(3 * timedAttemptClockSkew)
	request := timedFixtureRequest(t, f, future)
	_, err := f.client.Create(ctx, request)
	requireCentralCode(t, err, "connection_not_admitted")
	_, err = f.client.CancelCreate(ctx, request.attempt())
	requireCentralCode(t, err, "connection_not_admitted")
	clock.Store(future.Unix())
	first, err := f.client.Create(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := f.client.DisconnectProvider(ctx, first.ID, request.Recipient)
	if err != nil || outcome.ProviderRevocation != RevocationUnsupported {
		t.Fatal("expected the original provider-revocation receipt", err)
	}
	later := future.Add(2 * timedAttemptLifetime)
	clock.Store(later.Unix())
	if err := pruneTransientState(f.vault, later); err != nil {
		t.Fatal(err)
	}
	outcome, err = f.client.DisconnectProvider(ctx, first.ID, request.Recipient)
	if err != nil || outcome.ProviderRevocation != RevocationUnsupported {
		t.Fatal("timed maintenance must preserve separate provider-revocation records", err)
	}
}

func TestTimedCreateChecksDeadlineAgainAtCommit(t *testing.T) {
	f := newCentralServerFixture(t)
	start := time.Now().UTC().Truncate(time.Second)
	request := timedFixtureRequest(t, f, start)
	var calls atomic.Int32
	f.backend.Load().now = func() time.Time {
		if calls.Add(1) == 1 {
			return start
		}
		return start.Add(2 * timedAttemptLifetime)
	}
	_, err := f.client.Create(t.Context(), request)
	requireCentralCode(t, err, "connection_attempt_expired")
	var clock atomic.Int64
	setTimedFixtureClock(f, &clock, start)
	_, err = f.client.Create(t.Context(), request)
	requireCentralCode(t, err, "connection_attempt_expired")
	state, err := f.vault.View()
	if err != nil || len(state.Connections) != 0 {
		t.Fatal("create committed after crossing its deadline", err)
	}
}

func TestTimedCancellationPurgesOAuthGrantAfterQualificationAndMarkerExpire(t *testing.T) {
	f := newQualificationFixture(t)
	ctx := t.Context()
	request := f.createRequest()
	id, err := newTimedCreateAttemptID(f.now())
	if err != nil {
		t.Fatal(err)
	}
	request.AttemptID = id
	pending, err := f.client.Create(ctx, request)
	if err != nil || pending.AuthorizationURL == "" {
		t.Fatal("expected the synthetic OAuth handoff", err)
	}
	f.approve(t, pending)
	connected, err := f.client.Connection(ctx, pending.ID, request.Recipient)
	if err != nil || connected.Status != "connected" {
		t.Fatal("expected a committed synthetic token", err)
	}
	later := f.now().Add(90 * 24 * time.Hour)
	f.clock.Store(later.UnixNano())
	if err := pruneTransientState(f.vault, later); err != nil {
		t.Fatal(err)
	}
	state, err := f.vault.View()
	if err != nil || state.Extensions[request.attempt().key(f.client.Identity.ID())] != nil ||
		state.Connections[connected.ID].Token.AccessToken == "" {
		t.Fatal("maintenance removed the grant or retained the expired marker", err)
	}
	result, err := f.client.CancelCreate(ctx, request.attempt())
	if err != nil || !result.Canceled || result.ConnectionID != connected.ID {
		t.Fatal("expired qualification blocked local cleanup", err)
	}
	state, err = f.vault.View()
	if err != nil {
		t.Fatal(err)
	}
	closed := state.Connections[connected.ID]
	if closed.Public.Status != "disconnected" || closed.Token.AccessToken != "" ||
		closed.Token.RefreshToken != "" || closed.Public.AuthorizationURL != "" || closed.TransactionID != "" {
		t.Fatal("broker retained active credential material after timed cancellation")
	}
}
