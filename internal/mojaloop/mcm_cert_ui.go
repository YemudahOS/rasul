package mojaloop

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

//go:embed mcm_cert_ui.cjs
var mcmCertificateUIScript string

func addMCMCertificateValidationUI(raw []byte) ([]byte, error) {
	source := string(raw)
	const (
		containers = "      containers:\n"
		name       = "        - name: connection-manager-ui\n"
		hostname   = "      hostname: connection-manager-ui\n"
		start      = "{{- if and (eq .Values.ui.image.name \"mojaloop/connection-manager-ui\") (eq .Values.ui.image.version \"v1.10.0\") }}\n"
		end        = "{{- end }}\n"
	)
	for _, marker := range []string{containers, name, hostname} {
		if strings.Count(source, marker) != 1 {
			return nil, errors.New("the UI deployment template does not match the pinned Connection Manager chart")
		}
	}
	command, err := json.Marshal([]string{"node", "-e", mcmCertificateUIScript})
	if err != nil {
		return nil, err
	}
	init := fmt.Sprintf(`      initContainers:
        - name: rasul-mcm-certificate-ui
          image: "mojaloop/connection-manager-ui:v1.10.0"
          imagePullPolicy: {{ .Values.imagePullPolicy }}
          command: %s
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities: {drop: [ALL]}
          resources:
            requests: {cpu: 25m, memory: 32Mi}
            limits: {cpu: 250m, memory: 128Mi}
          volumeMounts: [{name: rasul-mcm-certificate-ui, mountPath: /rasul-mcm-ui}]
`, command)
	mounts := `          volumeMounts:
            - name: rasul-mcm-certificate-ui
              mountPath: /app/server/build/index.html
              subPath: index.html
              readOnly: true
            - name: rasul-mcm-certificate-ui
              mountPath: /app/server/build/static/js
              subPath: js
              readOnly: true
`
	volume := `      volumes:
        - name: rasul-mcm-certificate-ui
          emptyDir: {sizeLimit: 16Mi}
`
	source = strings.Replace(source, containers, start+init+end+containers, 1)
	source = strings.Replace(source, name, name+start+mounts+end, 1)
	source = strings.Replace(source, hostname, start+volume+end+hostname, 1)
	return []byte(source), nil
}
