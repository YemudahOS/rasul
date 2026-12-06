package mojaloop

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const mcmOnboardingScript = `const fs = require('node:fs');
const crypto = require('node:crypto');
const file = 'DfspOnboardService.js';
const original = fs.readFileSync('/opt/app/src/service/' + file);
const sha256 = crypto.createHash('sha256').update(original).digest('hex');
if (sha256 !== '87124b3a6bbc750ac412da12c980e6a26c2ec40ca74a34601a41a3318c625741') {
  throw new Error('The Connection Manager onboarding module differs from v3.1.2');
}
const source = original.toString('utf8');
const before = '  await pkiEngine.populateDFSPInternalIPWhitelistBundle(ipsBundle);';
const after = '  if (Object.keys(ipsBundle).length > 0) {\n    await pkiEngine.populateDFSPInternalIPWhitelistBundle(ipsBundle);\n  }';
fs.writeFileSync('/rasul-mcm-onboarding/' + file, source.replace(before, after), {mode: 0o444});`

func addMCMOnboardingCompatibility(raw []byte) ([]byte, error) {
	source := string(raw)
	const (
		containers = "      containers:\n"
		mounts     = "          volumeMounts:\n"
		volumes    = "      volumes:\n"
		start      = "{{- if and (eq .Values.api.image.name \"mojaloop/connection-manager-api\") (eq .Values.api.image.version \"v3.1.2\") }}\n"
		end        = "{{- end }}\n"
	)
	for _, marker := range []string{containers, mounts, volumes} {
		if strings.Count(source, marker) != 1 {
			return nil, errors.New("the API deployment template does not match the pinned Connection Manager chart")
		}
	}
	command, err := json.Marshal([]string{"node", "-e", mcmOnboardingScript})
	if err != nil {
		return nil, err
	}
	init := fmt.Sprintf(`      initContainers:
        - name: rasul-mcm-onboarding
          image: "mojaloop/connection-manager-api:v3.1.2"
          imagePullPolicy: {{ .Values.imagePullPolicy }}
          command: %s
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities: {drop: [ALL]}
          resources:
            requests: {cpu: 25m, memory: 32Mi}
            limits: {cpu: 250m, memory: 96Mi}
          volumeMounts: [{name: rasul-mcm-onboarding, mountPath: /rasul-mcm-onboarding}]
`, command)
	mount := `          - name: rasul-mcm-onboarding
            mountPath: /opt/app/src/service/DfspOnboardService.js
            subPath: DfspOnboardService.js
            readOnly: true
`
	volume := `        - name: rasul-mcm-onboarding
          emptyDir: {sizeLimit: 1Mi}
`
	source = strings.Replace(source, containers, start+init+end+containers, 1)
	source = strings.Replace(source, mounts, mounts+start+mount+end, 1)
	source = strings.Replace(source, volumes, volumes+start+volume+end, 1)
	return []byte(source), nil
}
