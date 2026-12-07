package mojaloop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

const adapterBackendLabel = "rasul.mojaloop.io/backend"

type dfspParticipant struct {
	ID         string `json:"id"`
	Active     bool   `json:"active"`
	Deployable bool   `json:"deployable"`
	Real       bool   `json:"real,omitempty"`
	Connection string `json:"connection,omitempty"`
}

type dfspAdapter struct {
	DFSP      string `json:"dfsp"`
	Backend   string `json:"backend"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Ready     int    `json:"ready"`
	Desired   int    `json:"desired"`
	Removable bool   `json:"removable"`
}

type adapterWorkload struct {
	Metadata struct {
		Name, Namespace string
		Labels          map[string]string
	}
	Spec struct {
		Replicas *int
		Template struct {
			Spec struct {
				Containers []struct {
					Name  string
					Image string
					Env   []struct{ Name, Value string }
				}
			}
		}
	}
	Status struct{ ReadyReplicas int }
}

func (c cluster) participants(ctx context.Context) ([]dfspParticipant, error) {
	raw, err := c.kubectl(ctx, nil, "get", "--raw", c.participantsPath())
	if err != nil {
		return nil, err
	}
	var participants []ledgerParticipant
	if err := json.Unmarshal(raw, &participants); err != nil {
		return nil, err
	}
	byID := make(map[string]dfspParticipant, len(participants))
	for _, p := range participants {
		if isParticipantID(p.Name) {
			byID[p.Name] = dfspParticipant{ID: p.Name, Active: p.IsActive == 1, Deployable: dfspID.MatchString(p.Name)}
		}
	}
	result := make([]dfspParticipant, 0, len(byID))
	for _, participant := range byID {
		result = append(result, participant)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

func isParticipantID(id string) bool {
	return id != "" && !strings.EqualFold(id, "hub")
}

func (c cluster) adapters(ctx context.Context) ([]dfspAdapter, error) {
	raw, err := c.kubectl(ctx, nil, "get", "deployments,statefulsets", "--all-namespaces", "-o", "json")
	if err != nil {
		return nil, err
	}
	var workloads struct{ Items []adapterWorkload }
	if err := json.Unmarshal(raw, &workloads); err != nil {
		return nil, err
	}
	result := []dfspAdapter{}
	var candidates []int
	for _, item := range workloads.Items {
		if adapter, ok := item.adapter(); ok {
			if adapter.Backend == "simulator" && dfspID.MatchString(adapter.DFSP) &&
				adapter.Namespace == "dfsp-"+adapter.DFSP && adapter.Namespace != c.namespace &&
				adapter.Name == dfspRelease+"-sim-"+adapter.DFSP+"-scheme-adapter" &&
				item.Metadata.Labels["app.kubernetes.io/instance"] == dfspRelease &&
				strings.HasPrefix(item.Metadata.Labels["helm.sh/chart"], simulatorChart+"-") {
				candidates = append(candidates, len(result))
			}
			result = append(result, adapter)
		}
	}
	if len(candidates) != 0 {
		// Read-only inventory is available even when namespace discovery is denied.
		raw, err := c.kubectl(ctx, nil, "get", "namespaces", "-l", managedLabel, "-o", "json")
		var namespaces struct{ Items []dfspNamespace }
		if err == nil && json.Unmarshal(raw, &namespaces) == nil {
			byName := make(map[string]dfspNamespace, len(namespaces.Items))
			for _, namespace := range namespaces.Items {
				byName[namespace.Metadata.Name] = namespace
			}
			for _, index := range candidates {
				adapter := &result[index]
				adapter.Removable = byName[adapter.Namespace].managedFor(adapter.DFSP)
			}
		}
	}
	sort.Slice(result, func(i, j int) bool {
		a, b := result[i], result[j]
		if a.DFSP != b.DFSP {
			return a.DFSP < b.DFSP
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})
	return result, nil
}

func (w adapterWorkload) adapter() (dfspAdapter, bool) {
	labels := w.Metadata.Labels
	backend := labels[adapterBackendLabel]
	labelled := backend == "simulator" || backend == "real"
	id := labels[managedLabel]
	var endpoint string
	found := false
	for _, container := range w.Spec.Template.Spec.Containers {
		image, _, _ := strings.Cut(container.Image, "@")
		image = image[strings.LastIndex(image, "/")+1:]
		image, _, _ = strings.Cut(image, ":")
		if image != "sdk-scheme-adapter" && !(labelled && container.Name == "scheme-adapter") {
			continue
		}
		found = true
		for _, env := range container.Env {
			switch env.Name {
			case "DFSP_ID":
				if env.Value != "" {
					id = env.Value
				}
			case "BACKEND_ENDPOINT":
				endpoint = env.Value
			}
		}
		break
	}
	if !isParticipantID(id) || (!found && !labelled) {
		return dfspAdapter{}, false
	}
	if !labelled {
		backend = "unknown"
		if w.usesChartSimulator(id, endpoint) {
			backend = "simulator"
		}
	}
	desired := 1
	if w.Spec.Replicas != nil {
		desired = *w.Spec.Replicas
	}
	return dfspAdapter{
		DFSP: id, Backend: backend, Name: w.Metadata.Name, Namespace: w.Metadata.Namespace,
		Ready: w.Status.ReadyReplicas, Desired: desired,
	}, true
}

func (w adapterWorkload) usesChartSimulator(id, endpoint string) bool {
	labels := w.Metadata.Labels
	if !strings.HasPrefix(labels["helm.sh/chart"], simulatorChart+"-") || labels["app.kubernetes.io/instance"] == "" {
		return false
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "http://" + endpoint
	}
	target, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	service := labels["app.kubernetes.io/instance"] + "-sim-" + id + "-backend"
	host := strings.TrimSuffix(target.Hostname(), ".")
	return host == service || host == service+"."+w.Metadata.Namespace ||
		host == service+"."+w.Metadata.Namespace+".svc" ||
		host == service+"."+w.Metadata.Namespace+".svc.cluster.local"
}

func (d *dashboard) dfspInventory(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	type inventory struct {
		Participants     []dfspParticipant `json:"participants"`
		Adapters         []dfspAdapter     `json:"adapters"`
		ParticipantError string            `json:"participantError,omitempty"`
		AdapterError     string            `json:"adapterError,omitempty"`
	}
	participantResults := make(chan struct {
		participants []dfspParticipant
		err          error
	}, 1)
	go func() {
		participants, err := d.cluster.participants(ctx)
		participantResults <- struct {
			participants []dfspParticipant
			err          error
		}{participants, err}
	}()
	adapters, adapterErr := d.cluster.adapters(ctx)
	ledger := <-participantResults
	realDFSPs, _ := d.cluster.realDFSPRecords(ctx)
	for i, participant := range ledger.participants {
		connection, registered := realDFSPs[participant.ID]
		if registered || slices.ContainsFunc(adapters, func(a dfspAdapter) bool { return a.Backend == "real" && a.DFSP == participant.ID }) {
			ledger.participants[i].Real = true
			ledger.participants[i].Deployable = false
			ledger.participants[i].Connection = connection
		}
	}
	result := inventory{Participants: ledger.participants, Adapters: adapters}
	if ledger.err != nil {
		result.ParticipantError = "Could not load DFSP IDs from the Hub ledger. Check that the switch is deployed and reachable."
	}
	if adapterErr != nil {
		result.AdapterError = "Could not list adapter workloads. Check Kubernetes access to deployments and statefulsets."
	}
	writeJSON(w, http.StatusOK, result)
}
