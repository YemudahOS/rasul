package mojaloop

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"
)

type mcmRevision struct {
	Revision int       `json:"revision"`
	Updated  time.Time `json:"updated"`
	Status   string    `json:"status"`
	Chart    string    `json:"chart"`
}

func mcmPending(status string) bool {
	return status == "pending-install" || status == "pending-upgrade" || status == "pending-rollback"
}

func (c cluster) latestMCMRevision(ctx context.Context) (mcmRevision, error) {
	out, err := c.helm(ctx, "history", mcmRelease, "--namespace", mcmNamespace, "--max", "1", "-o", "json")
	if err != nil {
		return mcmRevision{}, err
	}
	var revisions []mcmRevision
	if json.Unmarshal(out, &revisions) != nil || len(revisions) != 1 || revisions[0].Revision < 1 {
		return mcmRevision{}, errors.New("could not read the latest Connection Manager Helm revision")
	}
	return revisions[0], nil
}

func (rev mcmRevision) retryable(now time.Time, timeout time.Duration) bool {
	if rev.Chart != mcmChart+"-"+mcmVersion {
		return false
	}
	return rev.Status == "failed" || (mcmPending(rev.Status) && !rev.Updated.IsZero() &&
		now.Sub(rev.Updated) > max(timeout+5*time.Minute, 20*time.Minute))
}

func (d *dashboard) repairMCM(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Confirmed bool `json:"confirmed"`
	}
	if !decodeRequest(w, r, &req) || !req.Confirmed {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "confirm that no Helm operation is still running for Connection Manager"})
		return
	}
	target := d.configuredCluster()
	d.startOperation(w, "mcm", "", "Starting Connection Manager repair", target.retryMCM)
}

func (c cluster) retryMCM(ctx context.Context, progress func(string)) error {
	rev, err := c.latestMCMRevision(ctx)
	if err != nil {
		return err
	}
	if !rev.retryable(time.Now(), c.timeout) {
		return errors.New("Connection Manager has no eligible failed or interrupted Helm operation to retry")
	}
	progress(fmt.Sprintf("Reading saved settings for Connection Manager revision %d", rev.Revision))
	values, err := c.helm(ctx, "get", "values", mcmRelease, "--namespace", mcmNamespace,
		"--revision", strconv.Itoa(rev.Revision), "-o", "json")
	if err != nil {
		return errors.New("could not read the saved Connection Manager Helm values")
	}
	if bytes.Equal(bytes.TrimSpace(values), []byte("null")) {
		values = []byte("{}")
	}
	return c.applyMCMValues(ctx, string(values), &rev, progress)
}

func (c cluster) prepareMCMRetry(ctx context.Context, rev mcmRevision, progress func(string)) error {
	latest, err := c.latestMCMRevision(ctx)
	if err != nil {
		return err
	}
	if latest.Revision != rev.Revision || latest.Status != rev.Status || latest.Chart != rev.Chart ||
		!latest.retryable(time.Now(), c.timeout) {
		return errors.New("Connection Manager Helm state changed; refresh Rasul before retrying")
	}
	if !mcmPending(rev.Status) {
		return nil
	}
	progress(fmt.Sprintf("Marking interrupted Helm revision %d as failed so it can be retried", rev.Revision))
	name := "sh.helm.release.v1." + mcmRelease + ".v" + strconv.Itoa(rev.Revision)
	out, err := c.kubectl(ctx, nil, "--namespace", mcmNamespace, "get", "secret", name, "-o", "json")
	if err != nil {
		return errors.New("could not read the Connection Manager Helm release Secret")
	}
	patch, err := interruptedMCMReleasePatch(out, rev)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp("", "rasul-mcm-release-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(patch)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	// The resourceVersion in the patch prevents overwriting a concurrent Helm update.
	if _, err := c.kubectl(ctx, nil, "--namespace", mcmNamespace, "patch", "secret", name,
		"--type=merge", "--patch-file", file.Name(), "-o", "name"); err != nil {
		return errors.New("could not update the interrupted Helm revision; refresh Rasul and check for concurrent changes")
	}
	return nil
}

func interruptedMCMReleasePatch(raw []byte, rev mcmRevision) ([]byte, error) {
	const invalid = "the Helm release Secret does not match the interrupted Connection Manager revision"
	var secret struct {
		Type     string
		Metadata struct {
			ResourceVersion string
			Labels          map[string]string
		}
		Data map[string][]byte
	}
	if !mcmPending(rev.Status) || json.Unmarshal(raw, &secret) != nil || secret.Type != "helm.sh/release.v1" ||
		secret.Metadata.ResourceVersion == "" || secret.Metadata.Labels["owner"] != "helm" ||
		secret.Metadata.Labels["name"] != mcmRelease || secret.Metadata.Labels["version"] != strconv.Itoa(rev.Revision) ||
		secret.Metadata.Labels["status"] != rev.Status {
		return nil, errors.New(invalid)
	}
	packed, err := base64.StdEncoding.DecodeString(string(secret.Data["release"]))
	if err != nil {
		return nil, errors.New(invalid)
	}
	reader, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, errors.New(invalid)
	}
	record, err := io.ReadAll(io.LimitReader(reader, 16<<20))
	_ = reader.Close()
	if err != nil {
		return nil, errors.New(invalid)
	}
	var payload map[string]json.RawMessage
	var identity struct {
		Name, Namespace string
		Version         int
		Chart           struct {
			Metadata struct{ Name, Version string }
		}
	}
	var info map[string]json.RawMessage
	var status string
	if json.Unmarshal(record, &payload) != nil || json.Unmarshal(record, &identity) != nil ||
		identity.Name != mcmRelease || identity.Namespace != mcmNamespace || identity.Version != rev.Revision ||
		identity.Chart.Metadata.Name != mcmChart || identity.Chart.Metadata.Version != mcmVersion ||
		json.Unmarshal(payload["info"], &info) != nil || json.Unmarshal(info["status"], &status) != nil || status != rev.Status {
		return nil, errors.New(invalid)
	}
	info["status"] = json.RawMessage(`"failed"`)
	info["description"] = json.RawMessage(`"Interrupted Connection Manager operation marked failed by Rasul for retry"`)
	payload["info"], _ = json.Marshal(info)
	record, err = json.Marshal(payload)
	if err != nil {
		return nil, errors.New(invalid)
	}
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	_, err = writer.Write(record)
	if err := errors.Join(err, writer.Close()); err != nil {
		return nil, errors.New(invalid)
	}
	return json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": secret.Metadata.ResourceVersion, "labels": map[string]string{"status": "failed"}},
		"data":     map[string][]byte{"release": []byte(base64.StdEncoding.EncodeToString(buf.Bytes()))},
	})
}
