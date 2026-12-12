package store

import (
	"reflect"
	"testing"
)

// TestNoBareIDTenantGetters statically proves that no tenant-owned Store
// read/delete method accepts only (ctx, id) without an explicit workspace scope.
func TestNoBareIDTenantGetters(t *testing.T) {
	stType := reflect.TypeOf((*Store)(nil)).Elem()

	// Tenant-owned single-resource or collection methods that MUST require
	// (ctx, workspaceID, ...) as their first two parameters.
	mustBeWorkspaceScoped := map[string]int{
		"GetAPIKey":              3,
		"RevokeAPIKey":           4,
		"GetInstance":            3,
		"GetExecution":           3,
		"ListExecutions":         4,
		"GetPolicy":              3,
		"DeletePolicy":           3,
		"GetLLMProvider":         3,
		"DeleteLLMProvider":      3,
		"GetSecret":              3,
		"DeleteSecret":           3,
		"GetShare":               4,
		"DeleteShare":            4,
		"ListShares":             3,
		"GetApplication":         3,
		"GetRun":                 3,
		"ListRunSteps":           3,
		"GetInterrupt":           3,
		"GetModule":              3,
		"GetModuleVersion":       4,
		"ListModuleVersions":     3,
		"GetPersistentInstance":  3,
		"GetServingRelease":      3,
		"GetApplicationRelease":  4,
		"GetApplicationTestCase": 4,
	}

	stringType := reflect.TypeOf("")
	for name, wantParams := range mustBeWorkspaceScoped {
		m, ok := stType.MethodByName(name)
		if !ok {
			t.Fatalf("Store missing expected method %s", name)
		}
		if m.Type.NumIn() != wantParams {
			t.Errorf("Store.%s has %d params, want %d (must require workspaceID)", name, m.Type.NumIn(), wantParams)
			continue
		}
		if m.Type.In(1) != stringType {
			t.Errorf("Store.%s param 1 (workspaceID) has type %v, want string", name, m.Type.In(1))
		}
	}
}

// TestTenantLocationIsNarrow proves that TenantLocation exposes ONLY the
// owning workspace ID and resource kind — never specs, files, ciphertexts,
// secrets, or object bytes.
func TestTenantLocationIsNarrow(t *testing.T) {
	locType := reflect.TypeOf(TenantLocation{})
	if locType.NumField() != 2 {
		t.Fatalf("TenantLocation has %d fields, want exactly 2 (WorkspaceID, Kind)", locType.NumField())
	}
	allowed := map[string]bool{"WorkspaceID": true, "Kind": true}
	for i := 0; i < locType.NumField(); i++ {
		f := locType.Field(i)
		if !allowed[f.Name] {
			t.Errorf("TenantLocation exposes forbidden field %q (type %v)", f.Name, f.Type)
		}
	}
}
