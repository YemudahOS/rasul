package mojaloop

import "testing"

func TestHubButtonsUseConfiguredDeployments(t *testing.T) {
	c := cluster{namespace: "hub", backendRelease: "storage", switchRelease: "switch-live"}
	backend := release{Name: "storage", Namespace: "hub", Status: "deployed", Chart: "example-mojaloop-backend-16.0.0"}
	switchRelease := release{Name: "switch-live", Namespace: "hub", Status: "deployed", Chart: "mojaloop-16.0.0"}
	for _, tc := range []struct {
		name         string
		releases     []release
		backend, hub bool
	}{
		{"fresh cluster", nil, false, false},
		{"backend only", []release{backend}, true, false},
		{"switch only", []release{switchRelease}, false, true},
		{"complete", []release{backend, switchRelease}, true, true},
		{"failed switch", []release{backend, {Name: "switch-live", Namespace: "hub", Status: "failed", Chart: "mojaloop-16.0.0"}}, true, false},
		{"unrelated releases", []release{
			{Name: "storage", Namespace: "other", Status: "deployed", Chart: "example-mojaloop-backend-16.0.0"},
			{Name: "switch-live", Namespace: "hub", Status: "deployed", Chart: "mojaloop-simulator-15.2.0"},
		}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotBackend, gotHub := c.hubDeploymentState(tc.releases)
			if gotBackend != tc.backend || gotHub != tc.hub {
				t.Fatalf("backend=%t, switch=%t; want backend=%t, switch=%t", gotBackend, gotHub, tc.backend, tc.hub)
			}
		})
	}
}
