package security_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/MakFly/symfony-go/security"
)

func TestRoleHierarchyReachableRoleNames(t *testing.T) {
	hierarchy := security.NewRoleHierarchy(map[string][]string{
		"ROLE_ADMIN":       {"ROLE_USER"},
		"ROLE_SUPER_ADMIN": {"ROLE_ADMIN", "ROLE_ALLOWED_TO_SWITCH"},
		"ROLE_EDITOR":      {"ROLE_USER", "ROLE_AUTHOR"},
		"ROLE_AUTHOR":      {"ROLE_COMMENTER"},
	})
	cyclic := security.NewRoleHierarchy(map[string][]string{
		"ROLE_A":    {"ROLE_B"},
		"ROLE_B":    {"ROLE_C"},
		"ROLE_C":    {"ROLE_A", "ROLE_D"},
		"ROLE_SELF": {"ROLE_SELF"},
	})

	tests := []struct {
		name      string
		hierarchy *security.RoleHierarchy
		roles     []string
		want      []string
	}{
		{"role outside of the hierarchy", hierarchy, []string{"ROLE_FOO"}, []string{"ROLE_FOO"}},
		{"leaf role", hierarchy, []string{"ROLE_USER"}, []string{"ROLE_USER"}},
		{"direct inheritance", hierarchy, []string{"ROLE_ADMIN"}, []string{"ROLE_ADMIN", "ROLE_USER"}},
		{"transitive inheritance, breadth first", hierarchy, []string{"ROLE_SUPER_ADMIN"}, []string{"ROLE_SUPER_ADMIN", "ROLE_ADMIN", "ROLE_ALLOWED_TO_SWITCH", "ROLE_USER"}},
		{"inputs come first, then inherited", hierarchy, []string{"ROLE_EDITOR", "ROLE_ADMIN"}, []string{"ROLE_EDITOR", "ROLE_ADMIN", "ROLE_USER", "ROLE_AUTHOR", "ROLE_COMMENTER"}},
		{"duplicated inputs", hierarchy, []string{"ROLE_ADMIN", "ROLE_ADMIN", "ROLE_USER"}, []string{"ROLE_ADMIN", "ROLE_USER"}},
		{"inherited role is not a parent", hierarchy, []string{"ROLE_USER"}, []string{"ROLE_USER"}},
		{"nil roles", hierarchy, nil, []string{}},
		{"empty roles", hierarchy, []string{}, []string{}},
		{"cycle from A", cyclic, []string{"ROLE_A"}, []string{"ROLE_A", "ROLE_B", "ROLE_C", "ROLE_D"}},
		{"cycle from C", cyclic, []string{"ROLE_C"}, []string{"ROLE_C", "ROLE_A", "ROLE_D", "ROLE_B"}},
		{"self reference", cyclic, []string{"ROLE_SELF"}, []string{"ROLE_SELF"}},
		{"out of a cycle", cyclic, []string{"ROLE_D"}, []string{"ROLE_D"}},
		{"nil map", security.NewRoleHierarchy(nil), []string{"ROLE_ADMIN"}, []string{"ROLE_ADMIN"}},
		{"nil hierarchy", nil, []string{"ROLE_ADMIN", "ROLE_ADMIN"}, []string{"ROLE_ADMIN"}},
		{"zero hierarchy", &security.RoleHierarchy{}, []string{"ROLE_ADMIN"}, []string{"ROLE_ADMIN"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := slices.Clone(tt.roles)
			got := tt.hierarchy.ReachableRoleNames(tt.roles)
			if !slices.Equal(got, tt.want) {
				t.Errorf("ReachableRoleNames(%v) = %v, want %v", tt.roles, got, tt.want)
			}
			if !slices.Equal(tt.roles, input) {
				t.Errorf("input was modified: %v", tt.roles)
			}
			// Deterministic: map iteration order must not show through.
			for range 20 {
				if again := tt.hierarchy.ReachableRoleNames(tt.roles); !slices.Equal(again, got) {
					t.Fatalf("result is not deterministic: %v then %v", got, again)
				}
			}
		})
	}
}

func TestRoleHierarchyDoesNotRetainItsInput(t *testing.T) {
	config := map[string][]string{"ROLE_ADMIN": {"ROLE_USER"}}
	hierarchy := security.NewRoleHierarchy(config)

	config["ROLE_ADMIN"][0] = "ROLE_SUPER_ADMIN"
	config["ROLE_USER"] = []string{"ROLE_SUPER_ADMIN"}

	got := hierarchy.ReachableRoleNames([]string{"ROLE_ADMIN"})
	if want := []string{"ROLE_ADMIN", "ROLE_USER"}; !slices.Equal(got, want) {
		t.Errorf("hierarchy changed with its configuration map: %v, want %v", got, want)
	}

	// The returned slice belongs to the caller.
	got[1] = "ROLE_SUPER_ADMIN"
	if again := hierarchy.ReachableRoleNames([]string{"ROLE_ADMIN"}); again[1] != "ROLE_USER" {
		t.Errorf("hierarchy was modified through a result: %v", again)
	}
}

func TestRoleHierarchyLargeCycleTerminates(t *testing.T) {
	const size = 500
	config := make(map[string][]string, size)
	for i := range size {
		// A ring where every role also points back to the first one.
		config[fmt.Sprintf("ROLE_%d", i)] = []string{fmt.Sprintf("ROLE_%d", (i+1)%size), "ROLE_0"}
	}
	hierarchy := security.NewRoleHierarchy(config)

	got := hierarchy.ReachableRoleNames([]string{"ROLE_42"})
	if len(got) != size {
		t.Fatalf("reachable roles = %d, want %d", len(got), size)
	}
	if got[0] != "ROLE_42" {
		t.Errorf("first role = %q, want the input role", got[0])
	}
}
