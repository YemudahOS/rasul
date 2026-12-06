package platform

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSandboxPlanOnlyReportsOperationalMetadata(t *testing.T) {
	plan, err := decodeSandboxPlan("mojaloop", []byte(`
apiVersion: v1
kind: Secret
metadata:
  name: credentials
  annotations:
    private.example/annotation: private-annotation
stringData:
  password: private-value
---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: my-app
spec:
  replicas: 2
  template:
    spec:
      initContainers:
        - name: init
          image: example/init:v1
      containers:
        - name: app
          image: example/app:v1
          env:
            - name: PASSWORD
              value: private-env
          resources:
            requests: {cpu: 100m, memory: 128Mi}
  volumeClaimTemplates:
    - metadata: {name: data}
      spec:
        storageClassName: standard
        resources:
          requests: {storage: 5Gi}
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Images) != 2 || plan.Images[0] != "example/app:v1" || plan.Images[1] != "example/init:v1" {
		t.Fatalf("images: %v", plan.Images)
	}
	workload := plan.Objects[1].Workload
	if workload == nil || workload.Replicas == nil || *workload.Replicas != 2 ||
		workload.Containers[0].Resources.Requests["cpu"] != "100m" {
		t.Fatalf("workload: %+v", workload)
	}
	claims := plan.Objects[1].Claims
	if len(claims) != 1 || claims[0].Storage != "5Gi" {
		t.Fatalf("claims: %v", claims)
	}
	data, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private-") {
		t.Fatal("plan exposed chart configuration")
	}
}

func TestSandboxInstallRejectsExternalService(t *testing.T) {
	plan, err := decodeSandboxPlan("mojaloop", []byte(`
apiVersion: v1
kind: Service
metadata:
  name: admin
spec:
  type: NodePort
`))
	if err != nil {
		t.Fatal(err)
	}
	err = validateSandboxPlan([]sandboxPlan{plan}, "mojaloop")
	if err == nil || !strings.Contains(err.Error(), "must be internal") {
		t.Fatalf("expected service exposure error, got %v", err)
	}
}
