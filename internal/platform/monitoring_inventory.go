package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func (a *API) monitorInventory(parent context.Context) ([]workerNode, []json.RawMessage, []json.RawMessage, string) {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	nodes, err := a.Swarm.Nodes(ctx)
	if err != nil {
		return []workerNode{}, []json.RawMessage{}, []json.RawMessage{}, "Swarm inventory unavailable; monitoring reports may still arrive independently"
	}
	b, err := a.Swarm.Runner.Run(ctx, "docker", "service", "ls", "--filter", "label=rasul.managed=true", "--format", "{{json .}}")
	if err != nil {
		return nodes, []json.RawMessage{}, []json.RawMessage{}, "Service inventory unavailable"
	}
	services, err := monitorLines(b, 1000)
	if err != nil {
		return nodes, []json.RawMessage{}, []json.RawMessage{}, err.Error()
	}
	ids := []string{}
	for _, raw := range services {
		var service struct{ ID string }
		if json.Unmarshal(raw, &service) == nil && nodeIDRE.MatchString(service.ID) {
			ids = append(ids, service.ID)
		}
	}
	tasks := []json.RawMessage{}
	if len(ids) > 0 {
		args := append([]string{"docker", "service", "ps", "--no-trunc", "--format", "{{json .}}"}, ids...)
		b, err = a.Swarm.Runner.Run(ctx, args...)
		if err == nil {
			tasks, err = monitorLines(b, 2000)
		}
		if err != nil {
			return nodes, services, []json.RawMessage{}, "Task inventory unavailable"
		}
	}
	return nodes, services, tasks, ""
}
func monitorLines(data []byte, limit int) ([]json.RawMessage, error) {
	result := []json.RawMessage{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !json.Valid([]byte(line)) {
			return nil, fmt.Errorf("Invalid Swarm inventory response")
		}
		if len(result) >= limit {
			return result, fmt.Errorf("Swarm inventory exceeds monitoring limit")
		}
		result = append(result, json.RawMessage(line))
	}
	return result, nil
}
