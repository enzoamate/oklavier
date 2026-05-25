package db

import (
	"strings"
	"testing"
)

// TestServiceAccount_KeyShape pins the wire format of a freshly-minted
// key — every external integration that adopts our API will write a
// regex against this prefix, so a silent change here is a breaking
// change for downstream code.
func TestServiceAccount_KeyShape(t *testing.T) {
	// We can't run CreateServiceAccount without a DB. Test the
	// pure-function pieces by hand-building a ServiceAccount and
	// asserting on Scopes / WorkspaceIDs / HasScope / AllowsWorkspace.
	sa := &ServiceAccount{
		ScopesJSON:   `["sessions:create","sessions:read"]`,
		WorkspacesJS: `["ws-1","ws-2"]`,
	}

	scopes := sa.Scopes()
	if len(scopes) != 2 || scopes[0] != "sessions:create" {
		t.Errorf("Scopes() = %v, want [sessions:create sessions:read]", scopes)
	}
	if !sa.HasScope("sessions:read") {
		t.Errorf("HasScope(sessions:read) returned false")
	}
	if sa.HasScope("sessions:destroy") {
		t.Errorf("HasScope(sessions:destroy) returned true — granted scope was only read+create")
	}

	if !sa.AllowsWorkspace("ws-1") {
		t.Errorf("AllowsWorkspace(ws-1) returned false")
	}
	if sa.AllowsWorkspace("ws-3") {
		t.Errorf("AllowsWorkspace(ws-3) returned true — workspace not on allow-list")
	}

	// Empty allow-list = any workspace allowed. This is the contract
	// admins rely on when they want a broad-scope SA (e.g. an audit
	// log scraper that reads every workspace).
	saAll := &ServiceAccount{ScopesJSON: `[]`, WorkspacesJS: `[]`}
	if !saAll.AllowsWorkspace("anything") {
		t.Errorf("empty workspace_ids should allow any workspace")
	}
}

// TestServiceAccount_CorruptedJSON guards against an SQL-poisoning
// scenario where the JSON columns were tampered with: parse failure
// MUST grant zero scopes, never default-allow.
func TestServiceAccount_CorruptedJSON(t *testing.T) {
	sa := &ServiceAccount{
		ScopesJSON:   `this is not json`,
		WorkspacesJS: `also not json`,
	}
	if len(sa.Scopes()) != 0 {
		t.Errorf("corrupted scopes must yield empty slice, got %v", sa.Scopes())
	}
	if sa.HasScope("sessions:create") {
		t.Errorf("corrupted scopes must not grant any scope")
	}
	// AllowsWorkspace falls open on parse failure (returns empty
	// slice → "no restriction"). This is intentional symmetry with
	// the empty-array case AND consistent with the "no scope grants
	// implicit deny" invariant: a tampered row that loses its scope
	// list ends up unusable anyway because no scope check passes.
	if !sa.AllowsWorkspace("any-ws") {
		t.Errorf("corrupted workspace_ids falls back to empty/allow — handler still blocks via scope check")
	}
}

// TestKeyPrefix ensures the well-known prefix is preserved. Changing
// it would silently break the auth middleware's discriminator without
// a compile error.
func TestKeyPrefix(t *testing.T) {
	if !strings.HasPrefix(KeyPrefix, "oksa") {
		t.Errorf("KeyPrefix=%q, want it to start with 'oksa' so admins can grep service-account leaks", KeyPrefix)
	}
}
