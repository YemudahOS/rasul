package mojaloop

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"testing"
)

func TestHubMySQLSetupReusesSecretAndDoesNotRotateAccount(t *testing.T) {
	const password = `t'est\mysql`
	encoded := base64.StdEncoding.EncodeToString([]byte(password))
	var checkedLogin, finalized bool
	target := cluster{namespace: "mojaloop", run: func(_ context.Context, input []byte, bin string, args ...string) ([]byte, error) {
		if bin != "kubectl" || strings.Contains(strings.Join(args, " "), password) || strings.Contains(strings.Join(args, " "), encoded) {
			t.Fatal("database credential appeared in command arguments")
		}
		switch {
		case slices.Contains(args, "get") && slices.Contains(args, "namespace"):
			return []byte("namespace/mcm-test"), nil
		case slices.Contains(args, "get") && slices.Contains(args, "secret"):
			return []byte(`{"apiVersion":"v1","kind":"Secret","type":"Opaque","metadata":{"name":"mcm-db","resourceVersion":"42"},"data":{"password":"` + encoded + `"}}`), nil
		case slices.Contains(args, "replace"):
			if !strings.Contains(string(input), encoded) || !strings.Contains(string(input), `"resourceVersion":"42"`) || !strings.Contains(string(input), "hub-pending") {
				t.Fatal("Secret update did not preserve the current password and resource version")
			}
		case slices.Contains(args, "exec"):
			if strings.Contains(string(input), "ALTER USER") {
				t.Fatal("setup tried to rotate an existing MySQL account password")
			}
			if args[len(args)-1] == "" || !slices.Contains(args, "mysqldb-0") {
				t.Fatal("unexpected MySQL command")
			}
			if strings.Contains(args[len(args)-1], "SELECT 1") {
				checkedLogin = string(input) == password+"\n"
			} else if !strings.Contains(string(input), `IDENTIFIED BY 't''est\\mysql'`) {
				t.Fatal("password was not escaped in MySQL input")
			}
		case slices.Contains(args, "annotate"):
			finalized = checkedLogin && slices.Contains(args, mcmDBSource+"=hub")
		case slices.Contains(args, "deployment/"+mcmFullName+"-api"):
			return nil, nil
		default:
			t.Fatalf("unexpected Kubernetes command: %v", args)
		}
		return nil, nil
	}}
	err := target.setupMCMDatabase(context.Background(), true, "", func(message string) {
		if strings.Contains(message, password) || strings.Contains(message, encoded) {
			t.Fatal("database credential appeared in progress logs")
		}
	})
	if err != nil || !finalized {
		t.Fatalf("expected DB login and finalization, got %v", err)
	}
}
