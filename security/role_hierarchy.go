package security

import "slices"

// RoleHierarchy describes which roles include which other roles
// (Symfony: RoleHierarchy and the security.role_hierarchy configuration).
//
// It is immutable and safe for concurrent use. A nil *RoleHierarchy is an
// empty hierarchy.
type RoleHierarchy struct {
	// reachable maps a role to every role it includes, directly or not,
	// itself excluded, in breadth-first declaration order.
	reachable map[string][]string
}

// NewRoleHierarchy builds a hierarchy from a map of role to the roles it
// directly includes:
//
//	security.NewRoleHierarchy(map[string][]string{
//		"ROLE_ADMIN":       {"ROLE_USER"},
//		"ROLE_SUPER_ADMIN": {"ROLE_ADMIN", "ROLE_ALLOWED_TO_SWITCH"},
//	})
//
// The transitive closure is computed once, here. Cycles are allowed and
// harmless: the roles of a cycle simply include each other. The map is not
// retained.
func NewRoleHierarchy(hierarchy map[string][]string) *RoleHierarchy {
	reachable := make(map[string][]string, len(hierarchy))
	for main := range hierarchy {
		visited := map[string]struct{}{main: {}}
		var included []string
		queue := slices.Clone(hierarchy[main])
		for len(queue) > 0 {
			role := queue[0]
			queue = queue[1:]
			if _, seen := visited[role]; seen {
				continue
			}
			visited[role] = struct{}{}
			included = append(included, role)
			queue = append(queue, hierarchy[role]...)
		}
		reachable[main] = included
	}
	return &RoleHierarchy{reachable: reachable}
}

// ReachableRoleNames returns roles plus every role they include, directly or
// transitively (Symfony: RoleHierarchy::getReachableRoleNames).
//
// The result is de-duplicated and its order is deterministic: the given roles
// first, in their order, then the included roles of each given role in
// breadth-first declaration order. The input is not modified. A nil or empty
// input yields an empty result.
func (h *RoleHierarchy) ReachableRoleNames(roles []string) []string {
	result := make([]string, 0, len(roles))
	seen := make(map[string]struct{}, len(roles))
	add := func(role string) {
		if _, ok := seen[role]; !ok {
			seen[role] = struct{}{}
			result = append(result, role)
		}
	}
	for _, role := range roles {
		add(role)
	}
	if h == nil {
		return result
	}
	for _, role := range roles {
		for _, included := range h.reachable[role] {
			add(included)
		}
	}
	return result
}
