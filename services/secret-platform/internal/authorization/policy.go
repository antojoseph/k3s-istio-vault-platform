package authorization

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

type Policy struct {
	Subjects []Subject `json:"subjects"`
}

type Subject struct {
	SPIFFEID string   `json:"spiffeID"`
	Scopes   []string `json:"scopes"`
}

func Load(path string) (Policy, error) {
	policyBytes, err := os.ReadFile(path)
	if err != nil {
		return Policy{}, fmt.Errorf("read policy: %w", err)
	}
	var policy Policy
	if err := json.Unmarshal(policyBytes, &policy); err != nil {
		return Policy{}, fmt.Errorf("unmarshal policy: %w", err)
	}
	return policy, nil
}

func ScopeByID(policy Policy) map[string]map[string]struct{} {
	scopeByID := make(map[string]map[string]struct{}, len(policy.Subjects))
	for _, subject := range policy.Subjects {
		id := strings.TrimSpace(subject.SPIFFEID)
		if id == "" {
			continue
		}
		scopeSet := make(map[string]struct{}, len(subject.Scopes))
		for _, scope := range subject.Scopes {
			scope = strings.TrimSpace(scope)
			if scope == "" {
				continue
			}
			scopeSet[scope] = struct{}{}
		}
		scopeByID[id] = scopeSet
	}
	return scopeByID
}

func SubjectIDs(policy Policy) []string {
	seen := make(map[string]struct{}, len(policy.Subjects))
	ids := make([]string, 0, len(policy.Subjects))
	for _, subject := range policy.Subjects {
		id := strings.TrimSpace(subject.SPIFFEID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
