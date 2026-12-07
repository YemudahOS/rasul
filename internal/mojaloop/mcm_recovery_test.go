package mojaloop

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"testing"
	"time"
)

func TestInterruptedMCMReleaseRetainsStoredSettingsAndManifest(t *testing.T) {
	const stored = `{"name":"mcm","namespace":"mcm-test","version":2,"chart":{"metadata":{"name":"connection-manager","version":"17.2.0"}},"info":{"status":"pending-upgrade","description":"Preparing upgrade"},"config":{"db":{"passwordSecret":"mcm-db"}},"manifest":"stored workload manifest"}`
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write([]byte(stored)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"type": "helm.sh/release.v1",
		"metadata": map[string]any{
			"resourceVersion": "42",
			"labels": map[string]string{
				"owner": "helm", "name": mcmRelease, "version": "2", "status": "pending-upgrade",
			},
		},
		"data": map[string][]byte{"release": []byte(base64.StdEncoding.EncodeToString(compressed.Bytes()))},
	})
	if err != nil {
		t.Fatal(err)
	}
	rev := mcmRevision{Revision: 2, Status: "pending-upgrade"}
	patch, err := interruptedMCMReleasePatch(raw, rev)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(patch, []byte(`"resourceVersion":"42"`)) || !bytes.Contains(patch, []byte(`"status":"failed"`)) {
		t.Fatal("release patch omitted the resource version or the updated Helm label")
	}
	var updated struct{ Data map[string][]byte }
	if err := json.Unmarshal(patch, &updated); err != nil {
		t.Fatal(err)
	}
	packed, err := base64.StdEncoding.DecodeString(string(updated.Data["release"]))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	record, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"status":"failed"`, `"passwordSecret":"mcm-db"`, `"manifest":"stored workload manifest"`} {
		if !bytes.Contains(record, []byte(field)) {
			t.Errorf("updated release omitted %s", field)
		}
	}
	rev.Revision++
	if _, err := interruptedMCMReleasePatch(raw, rev); err == nil {
		t.Fatal("accepted a different Helm revision")
	}
}

func TestOnlyOldPendingMCMRevisionsCanBeRepaired(t *testing.T) {
	now := time.Now()
	rev := mcmRevision{Revision: 2, Status: "pending-install", Chart: mcmChart + "-" + mcmVersion}
	rev.Updated = now.Add(-10 * time.Minute)
	if rev.retryable(now, 15*time.Minute) {
		t.Fatal("accepted a current Helm operation")
	}
	rev.Updated = now.Add(-30 * time.Minute)
	if !rev.retryable(now, 15*time.Minute) {
		t.Fatal("rejected an old pending revision")
	}
	rev.Status = "deployed"
	if rev.retryable(now, 15*time.Minute) {
		t.Fatal("accepted a deployed release")
	}
}
