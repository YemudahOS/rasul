package platform

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

type sandboxChange struct {
	Release string   `json:"release"`
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

func (r sandboxRunner) diff() ([]sandboxChange, error) {
	version, err := r.serverVersion()
	if err != nil {
		return nil, err
	}
	plans, err := r.plan(version)
	if err != nil {
		return nil, err
	}
	data, err := r.helmCommand("list", "--all", "-o", "json").Output()
	if err != nil {
		return nil, fmt.Errorf("list recorded releases: %w", err)
	}
	var releases []struct{ Name string }
	if err := json.Unmarshal(data, &releases); err != nil {
		return nil, err
	}
	present := map[string]bool{}
	for _, release := range releases {
		present[release.Name] = true
	}
	var changes []sandboxChange
	for _, plan := range plans {
		var current []sandboxObject
		if present[plan.Release] {
			for _, view := range []string{"manifest", "hooks"} {
				raw, err := r.helmCommand("get", view, plan.Release).Output()
				if err != nil {
					return nil, fmt.Errorf("read recorded %s for %s: %w", view, plan.Release, err)
				}
				recorded, err := decodeSandboxPlan(plan.Release, raw)
				if err != nil {
					return nil, err
				}
				current = append(current, recorded.Objects...)
			}
		}
		before, after := r.objectIdentities(current), r.objectIdentities(plan.Objects)
		changes = append(changes, sandboxChange{
			Release: plan.Release,
			Added:   differentIdentities(after, before),
			Removed: differentIdentities(before, after),
		})
	}
	return changes, nil
}

func (r sandboxRunner) objectIdentities(objects []sandboxObject) map[string]bool {
	identities := make(map[string]bool, len(objects))
	for _, object := range objects {
		group := "core"
		if apiGroup, _, ok := strings.Cut(object.API, "/"); ok {
			group = apiGroup
		}
		namespace := object.Metadata.Namespace
		if namespace == "" {
			namespace = r.profile.Namespace
		}
		identity := fmt.Sprintf("%s %s/%s (%s)", object.Kind, namespace, object.Metadata.Name, group)
		if object.Hook != "" {
			identity += " · " + object.Hook
		}
		identities[identity] = true
	}
	return identities
}

func differentIdentities(left, right map[string]bool) []string {
	out := []string{}
	for identity := range left {
		if !right[identity] {
			out = append(out, identity)
		}
	}
	sort.Strings(out)
	return out
}
