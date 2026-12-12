package cloud

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestTenantScopeValidation(t *testing.T) {
	var zero TenantScope
	if zero.Valid() {
		t.Fatal("zero TenantScope must not be valid")
	}
	if !errors.Is(zero.Validate(), ErrInvalidScope) {
		t.Fatalf("zero Validate() = %v, want ErrInvalidScope", zero.Validate())
	}
	if zero.Namespace() != "" {
		t.Fatalf("zero Namespace() = %q, want empty", zero.Namespace())
	}

	bad := []string{
		"",
		" ",
		"ws/1",
		"ws\\1",
		"../ws_1",
		"ws_1..2",
		"ws 1",
		"-ws_1",
		"_ws_1",
		"ws_1\x00",
		strings.Repeat("a", 129),
	}
	for _, id := range bad {
		if _, err := NewTenantScope(id); !errors.Is(err, ErrInvalidScope) {
			t.Errorf("NewTenantScope(%q) err=%v, want ErrInvalidScope", id, err)
		}
	}

	sA, err := NewTenantScope("ws_alpha")
	if err != nil {
		t.Fatalf("NewTenantScope(ws_alpha): %v", err)
	}
	sB, err := NewTenantScope("ws_beta")
	if err != nil {
		t.Fatalf("NewTenantScope(ws_beta): %v", err)
	}
	if !sA.Valid() || sA.WorkspaceID() != "ws_alpha" {
		t.Fatalf("unexpected sA: %+v", sA)
	}
	if sA.Equal(sB) || sA.Equal(zero) || zero.Equal(zero) {
		t.Fatal("Equal should be false for distinct or zero scopes")
	}
	if !sA.Equal(sA) {
		t.Fatal("Equal should be true for identical valid scope")
	}
	if sA.Namespace() == sB.Namespace() || strings.Contains(sA.Namespace(), "ws_alpha") {
		t.Fatalf("namespace must be unique and non-reversible: A=%s B=%s", sA.Namespace(), sB.Namespace())
	}
}

func TestObjectRefIsolationAndParsing(t *testing.T) {
	scopeA, _ := NewTenantScope("ws_alpha")
	scopeB, _ := NewTenantScope("ws_beta")
	var zeroScope TenantScope
	var zeroRef ObjectRef

	if !errors.Is(zeroRef.ValidateFor(scopeA), ErrInvalidRef) {
		t.Fatalf("zeroRef.ValidateFor(scopeA) = %v, want ErrInvalidRef", zeroRef.ValidateFor(scopeA))
	}
	if _, err := NewObjectRef(zeroScope, ObjectKindPreview, "abcdef123456"); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("NewObjectRef(zeroScope) = %v, want ErrInvalidScope", err)
	}
	if _, err := NewObjectRef(scopeA, ObjectKind("bad"), "abcdef123456"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("NewObjectRef(bad kind) = %v, want ErrInvalidRef", err)
	}
	if _, err := NewObjectRef(scopeA, ObjectKindPreview, "../escape"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("NewObjectRef(traversal) = %v, want ErrInvalidRef", err)
	}

	refA, err := NewObjectRef(scopeA, ObjectKindPreview, "rnd_1234567890")
	if err != nil {
		t.Fatalf("NewObjectRef: %v", err)
	}
	if err := refA.ValidateFor(scopeA); err != nil {
		t.Fatalf("refA.ValidateFor(scopeA): %v", err)
	}
	if !errors.Is(refA.ValidateFor(scopeB), ErrCrossTenant) {
		t.Fatalf("refA.ValidateFor(scopeB) = %v, want ErrCrossTenant", refA.ValidateFor(scopeB))
	}
	if !errors.Is(refA.ValidateFor(zeroScope), ErrInvalidScope) {
		t.Fatalf("refA.ValidateFor(zeroScope) = %v, want ErrInvalidScope", refA.ValidateFor(zeroScope))
	}

	parsed, err := ParseObjectRef(scopeA, refA.Key())
	if err != nil || parsed.Key() != refA.Key() {
		t.Fatalf("ParseObjectRef(scopeA) = (%+v, %v)", parsed, err)
	}
	if _, err := ParseObjectRef(scopeB, refA.Key()); !errors.Is(err, ErrCrossTenant) {
		t.Fatalf("ParseObjectRef(scopeB, keyA) = %v, want ErrCrossTenant", err)
	}
	if _, err := ParseObjectRef(scopeA, "tenant/nothex/preview/rnd_1234567890"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("ParseObjectRef(bad ns) = %v, want ErrInvalidRef", err)
	}
}

func TestTenantAndOperatorSecretRefsAndAAD(t *testing.T) {
	scopeA, _ := NewTenantScope("ws_alpha")
	scopeB, _ := NewTenantScope("ws_beta")
	var zeroScope TenantScope
	var zeroTenantRef TenantSecretRef
	var zeroOpRef OperatorSecretRef

	if !errors.Is(zeroTenantRef.ValidateFor(scopeA), ErrInvalidRef) {
		t.Fatalf("zeroTenantRef.ValidateFor = %v, want ErrInvalidRef", zeroTenantRef.ValidateFor(scopeA))
	}
	if !errors.Is(zeroOpRef.Validate(), ErrInvalidRef) {
		t.Fatalf("zeroOpRef.Validate = %v, want ErrInvalidRef", zeroOpRef.Validate())
	}

	refA, err := NewTenantSecretRef(scopeA, "sec_abc123", "OPENAI_KEY")
	if err != nil {
		t.Fatalf("NewTenantSecretRef: %v", err)
	}
	if err := refA.ValidateFor(scopeA); err != nil {
		t.Fatalf("refA.ValidateFor(scopeA): %v", err)
	}
	if !errors.Is(refA.ValidateFor(scopeB), ErrCrossTenant) {
		t.Fatalf("refA.ValidateFor(scopeB) = %v, want ErrCrossTenant", refA.ValidateFor(scopeB))
	}
	if !errors.Is(refA.ValidateFor(zeroScope), ErrInvalidScope) {
		t.Fatalf("refA.ValidateFor(zeroScope) = %v, want ErrInvalidScope", refA.ValidateFor(zeroScope))
	}
	if _, err := NewTenantSecretRef(scopeA, "../bad", "NAME"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("traversal secretID err=%v, want ErrInvalidRef", err)
	}
	if _, err := NewTenantSecretRef(scopeA, "sec_1", "a/b"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("slash secret name err=%v, want ErrInvalidRef", err)
	}

	opRef, err := NewOperatorSecretRef("worker_shared_key")
	if err != nil || !opRef.Valid() || opRef.Name() != "worker_shared_key" {
		t.Fatalf("NewOperatorSecretRef: (%+v, %v)", opRef, err)
	}
	if _, err := NewOperatorSecretRef("../worker_key"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("traversal operator secret err=%v, want ErrInvalidRef", err)
	}

	aadA, err := TenantAAD(scopeA, "vault_secret", "sec_1")
	if err != nil {
		t.Fatalf("TenantAAD A: %v", err)
	}
	aadB, err := TenantAAD(scopeB, "vault_secret", "sec_1")
	if err != nil {
		t.Fatalf("TenantAAD B: %v", err)
	}
	if bytes.Equal(aadA, aadB) {
		t.Fatal("distinct workspaces must produce distinct AAD")
	}
	if _, err := TenantAAD(zeroScope, "vault_secret", "sec_1"); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("TenantAAD(zeroScope) = %v, want ErrInvalidScope", err)
	}
}
