package mojaloop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const mcmDBSecret = "mcm-db"
const mcmDBSource = "rasul.mojaloop.io/mcm-db-source"

func (d *dashboard) configureMCMDatabase(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UseHub   bool   `json:"useHub"`
		Password string `json:"password"`
	}
	if !decodeRequest(w, r, &req) || len(req.Password) > 512 || strings.ContainsAny(req.Password, "\r\n\x00") ||
		(req.UseHub && req.Password != "") || (!req.UseHub && req.Password == "") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter an existing database password or select Hub MySQL to generate one"})
		return
	}
	d.startOperation(w, "mcm-database", "", "Configuring the Connection Manager database", func(ctx context.Context, progress func(string)) error {
		return d.cluster.setupMCMDatabase(ctx, req.UseHub, req.Password, progress)
	})
}

func (c cluster) setupMCMDatabase(ctx context.Context, useHub bool, password string, progress func(string)) error {
	if err := c.ensureMCMNamespace(ctx); err != nil {
		return err
	}
	source := "existing"
	if useHub {
		source = "hub-pending"
	}
	progress("Saving the MCM database password in Kubernetes")
	password, err := c.saveMCMDBSecret(ctx, source, password)
	if err != nil {
		return err
	}
	if useHub {
		progress("Preparing the dedicated MCM database and checking its MySQL login")
		if err := c.prepareHubMCMDatabase(ctx, password); err != nil {
			return err
		}
		if _, err := c.kubectl(ctx, nil, "--namespace", mcmNamespace, "annotate", "secret", mcmDBSecret, mcmDBSource+"=hub", "--overwrite"); err != nil {
			return errors.New("Hub MySQL is ready, but Rasul could not finalize its database Secret configuration")
		}
	}
	deployment := "deployment/" + mcmFullName + "-api"
	args := []string{"--namespace", mcmNamespace}
	out, err := c.kubectl(ctx, nil, append(args, "get", deployment, "--ignore-not-found", "-o", "name")...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) == "" {
		progress("The MCM database Secret will be used on installation")
		return nil
	}
	if err := c.patchMCMDatabase(ctx, deployment, useHub); err != nil {
		return err
	}
	progress("MCM database Secret saved and API rollout requested")
	return nil
}

func (c cluster) ensureMCMNamespace(ctx context.Context) error {
	out, err := c.kubectl(ctx, nil, "get", "namespace", mcmNamespace, "--ignore-not-found", "-o", "name")
	if err != nil || strings.TrimSpace(string(out)) != "" {
		return err
	}
	if _, err := c.kubectl(ctx, nil, "create", "namespace", mcmNamespace); err != nil {
		return fmt.Errorf("create the MCM namespace: %w", err)
	}
	return nil
}

func (c cluster) saveMCMDBSecret(ctx context.Context, source, password string) (string, error) {
	var secret struct {
		APIVersion string                     `json:"apiVersion"`
		Kind       string                     `json:"kind"`
		Type       string                     `json:"type"`
		Metadata   map[string]json.RawMessage `json:"metadata"`
		Data       map[string][]byte          `json:"data"`
		Immutable  *bool                      `json:"immutable,omitempty"`
	}
	args := []string{"--namespace", mcmNamespace}
	out, err := c.kubectl(ctx, nil, append(args, "get", "secret", mcmDBSecret, "--ignore-not-found", "-o", "json")...)
	if err != nil {
		return "", errors.New("could not read the MCM database Secret")
	}
	verb := "create"
	if len(out) != 0 {
		if err := json.Unmarshal(out, &secret); err != nil || secret.Type != "Opaque" || secret.Metadata == nil {
			return "", errors.New("the existing MCM database Secret is not an Opaque Secret")
		}
		verb = "replace"
	} else {
		secret.APIVersion, secret.Kind, secret.Type = "v1", "Secret", "Opaque"
		secret.Metadata = map[string]json.RawMessage{"name": json.RawMessage(`"` + mcmDBSecret + `"`)}
	}
	if password == "" {
		password = string(secret.Data["password"])
		if password == "" {
			var random [32]byte
			if _, err := rand.Read(random[:]); err != nil {
				return "", err
			}
			password = hex.EncodeToString(random[:])
		}
	}
	annotations := map[string]string{}
	if raw := secret.Metadata["annotations"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &annotations); err != nil {
			return "", errors.New("could not read annotations on the MCM database Secret")
		}
	}
	if annotations == nil {
		annotations = map[string]string{}
	}
	// Drop the client-side apply copy of Secret data when taking over password updates.
	delete(annotations, "kubectl.kubernetes.io/last-applied-configuration")
	annotations[mcmDBSource] = source
	secret.Metadata["annotations"], _ = json.Marshal(annotations)
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	secret.Data["password"] = []byte(password)
	body, err := json.Marshal(secret)
	if err != nil {
		return "", err
	}
	if _, err := c.kubectl(ctx, body, append(args, verb, "-f", "-", "-o", "name")...); err != nil {
		return "", fmt.Errorf("could not %s the MCM database Secret; check Kubernetes permissions and whether the Secret is immutable", verb)
	}
	return password, nil
}

func (c cluster) prepareHubMCMDatabase(ctx context.Context, password string) error {
	if strings.ContainsAny(password, "\r\n\x00") || !utf8.ValidString(password) {
		return errors.New("the existing MCM database Secret contains an unsupported password")
	}
	const root = `export MYSQL_PWD="${MYSQL_ROOT_PASSWORD:-}"
if [ -z "$MYSQL_PWD" ] && [ -n "${MYSQL_ROOT_PASSWORD_FILE:-}" ]; then
  MYSQL_PWD="$(cat "$MYSQL_ROOT_PASSWORD_FILE")"
fi
: "${MYSQL_PWD:?Hub MySQL root credential is missing}"
exec mysql --binary-mode --default-character-set=utf8mb4 --protocol=socket -u root`
	escaped := strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(password)
	sql := "SET SESSION sql_mode = '';\nCREATE DATABASE IF NOT EXISTS `mcm`;\n" +
		"CREATE USER IF NOT EXISTS 'mcm'@'%' IDENTIFIED BY '" + escaped + "';\n" +
		"GRANT ALL PRIVILEGES ON `mcm`.* TO 'mcm'@'%';\n"
	args := []string{"--namespace", c.namespace, "exec", "-i", "mysqldb-0", "--", "sh", "-ec"}
	if _, err := c.kubectl(ctx, []byte(sql), append(args, root)...); err != nil {
		return errors.New("could not prepare the MCM schema and account on Hub MySQL; check that mysqldb-0 is running and its root credential is available")
	}
	const login = `IFS= read -r MYSQL_PWD
export MYSQL_PWD
exec mysql --protocol=tcp -h 127.0.0.1 -u mcm -D mcm -e 'SELECT 1'`
	if _, err := c.kubectl(ctx, []byte(password+"\n"), append(args, login)...); err != nil {
		return errors.New("Hub MySQL rejected the password for the existing mcm account; save its current password using Existing database, then retry Hub MySQL setup")
	}
	return nil
}

func (c cluster) mcmDBHost() string { return "mysqldb." + c.namespace + ".svc.cluster.local" }

func (c cluster) patchMCMDatabase(ctx context.Context, deployment string, useHub bool) error {
	type object = map[string]any
	env := []object{{"name": "DATABASE_PASSWORD", "value": nil, "valueFrom": object{
		"secretKeyRef": object{"name": mcmDBSecret, "key": "password"}, "configMapKeyRef": nil, "fieldRef": nil, "resourceFieldRef": nil,
	}}}
	if useHub {
		for name, value := range map[string]string{"DATABASE_HOST": c.mcmDBHost(), "DATABASE_USER": "mcm", "DATABASE_SCHEMA": "mcm", "DATABASE_PORT": "3306"} {
			env = append(env, object{"name": name, "value": value, "valueFrom": nil})
		}
	}
	patch, _ := json.Marshal(object{"spec": object{"template": object{
		"metadata": object{"annotations": object{"rasul.mojaloop.io/mcm-db-updated-at": time.Now().UTC().Format(time.RFC3339Nano)}},
		"spec":     object{"containers": []object{{"name": "connection-manager-api", "env": env}}},
	}}})
	_, err := c.kubectl(ctx, nil, "--namespace", mcmNamespace, "patch", deployment, "--type=strategic", "--patch", string(patch))
	if err != nil {
		return errors.New("the database Secret was saved, but Rasul could not update the MCM API Deployment")
	}
	return nil
}

func (c cluster) mcmDBHelmArgs(ctx context.Context) ([]string, error) {
	source, err := c.kubectl(ctx, nil, "--namespace", mcmNamespace, "get", "secret", mcmDBSecret, "--ignore-not-found", "-o", `jsonpath={.metadata.annotations.rasul\.mojaloop\.io/mcm-db-source}`)
	if err != nil {
		return nil, errors.New("could not read the MCM database Secret configuration")
	}
	switch strings.TrimSpace(string(source)) {
	case "hub":
		return []string{"--set-string", "db.passwordSecret=" + mcmDBSecret + ",db.passwordSecretKey=password,db.host=" + c.mcmDBHost() + ",db.user=mcm,db.schema=mcm", "--set", "db.port=3306"}, nil
	case "existing":
		return []string{"--set-string", "db.passwordSecret=" + mcmDBSecret + ",db.passwordSecretKey=password"}, nil
	case "hub-pending":
		return nil, errors.New("finish the Hub MySQL setup in Rasul before installing Connection Manager")
	default:
		return nil, nil
	}
}
