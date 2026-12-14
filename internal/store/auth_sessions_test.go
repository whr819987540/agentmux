package store

import (
	"context"
	"testing"
)

// R3-L-03: the session revocation state survives a reopen, expired revocations
// are dropped, and an epoch bump makes the individual revocations unnecessary.
func TestR3L03_AuthSessionStateRoundTrip(t *testing.T) {
	st, path := openArchiveTestStore(t)
	ctx := context.Background()

	got, err := st.LoadAuthSessionState(ctx, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if got.Epoch != 0 || got.LegacyCookiesRevoked || len(got.Revoked) != 0 {
		t.Fatalf("fresh state = %+v, want zero", got)
	}

	if err := st.RevokeAuthSession(ctx, "old", 1500, 1000); err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeAuthSession(ctx, "new", 5000, 1000); err != nil {
		t.Fatal(err)
	}
	// Re-revoking never shortens an entry.
	if err := st.RevokeAuthSession(ctx, "new", 3000, 1000); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	got, err = st.LoadAuthSessionState(ctx, 2000) // "old" expired
	if err != nil {
		t.Fatal(err)
	}
	if !got.LegacyCookiesRevoked || len(got.Revoked) != 1 || got.Revoked["new"] != 5000 {
		t.Fatalf("after reopen = %+v, want legacy revoked and only new until 5000", got)
	}

	if err := st.BumpAuthSessionEpoch(ctx, 3); err != nil {
		t.Fatal(err)
	}
	got, err = st.LoadAuthSessionState(ctx, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if got.Epoch != 3 || !got.LegacyCookiesRevoked || len(got.Revoked) != 0 {
		t.Fatalf("after epoch bump = %+v, want epoch 3, legacy revoked, no individual revocations", got)
	}

	// None of this leaks into the user preferences.
	prefs, err := st.GetPreferences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if def := DefaultPreferences(); prefs.Theme != def.Theme || prefs.LaunchMode != def.LaunchMode {
		t.Fatalf("preferences changed: %+v", prefs)
	}
}
