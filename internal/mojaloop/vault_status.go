package mojaloop

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

type vaultContainerExit struct {
	Reason   string
	ExitCode int
}

type vaultContainerStatus struct {
	Name  string
	State struct {
		Waiting    *struct{ Reason, Message string }
		Terminated *vaultContainerExit
	}
	LastState struct{ Terminated *vaultContainerExit }
}

func (c cluster) vaultPodStartup(ctx context.Context) string {
	out, err := c.kubectl(ctx, nil, "--namespace", vaultNamespace, "get", "pod", vaultPodName, "-o", "json")
	if err != nil {
		return ""
	}
	var pod struct {
		Status struct {
			Phase                 string
			ContainerStatuses     []vaultContainerStatus
			InitContainerStatuses []vaultContainerStatus
			Conditions            []struct{ Type, Status, Message string }
		}
	}
	if err := json.Unmarshal(out, &pod); err != nil {
		return ""
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == "PodScheduled" && condition.Status == "False" {
			return "Vault pod is waiting to be scheduled" + vaultStartupDetail(condition.Message)
		}
	}
	for _, container := range pod.Status.InitContainerStatuses {
		if container.State.Terminated != nil && container.State.Terminated.ExitCode == 0 {
			continue
		}
		if state := container.startupMessage("Vault init container " + container.Name); state != "" {
			return state
		}
	}
	for _, container := range pod.Status.ContainerStatuses {
		if container.Name == vaultContainer {
			return container.startupMessage("Vault container")
		}
	}
	if pod.Status.Phase == "Pending" {
		return "Vault pod is pending and its container has not started yet"
	}
	return ""
}

func (c vaultContainerStatus) startupMessage(name string) string {
	if waiting := c.State.Waiting; waiting != nil {
		state := name + " is waiting"
		if waiting.Reason != "" {
			state += " (" + waiting.Reason + ")"
		}
		if last := c.LastState.Terminated; last != nil && last.ExitCode != 0 {
			state += fmt.Sprintf(". Previous exit code %d", last.ExitCode)
		}
		return state + vaultStartupDetail(waiting.Message)
	}
	if exited := c.State.Terminated; exited != nil {
		return fmt.Sprintf("%s exited with code %d%s", name, exited.ExitCode, vaultStartupDetail(exited.Reason))
	}
	return ""
}

func vaultStartupDetail(message string) string {
	message = strings.Join(strings.Fields(message), " ")
	if message == "" {
		return ""
	}
	return fmt.Sprintf(" · %.800s", message)
}
