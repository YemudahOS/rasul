package mojaloop

const backendValues = `
kafka:
  image:
    repository: bitnamilegacy/kafka
mysql:
  image:
    repository: bitnamilegacy/mysql
cl-mongodb:
  image:
    repository: bitnamilegacy/mongodb
cep-mongodb:
  image:
    repository: bitnamilegacy/mongodb
ttk-mongodb:
  image:
    repository: bitnamilegacy/mongodb
ttksims-redis:
  image:
    repository: bitnamilegacy/redis
auth-svc-redis:
  image:
    repository: bitnamilegacy/redis
`

const traefikValues = `
quoting-service:
  quoting-service:
    ingress:
      className: traefik
ml-testing-toolkit:
  ml-testing-toolkit-backend:
    ingress:
      className: traefik
  ml-testing-toolkit-frontend:
    ingress:
      className: traefik
`

const simulatorValues = `
ingress:
  enabled: false
simulators:
  "%s": {}
defaults:
  ingress:
    enabled: false
  config:
    schemeAdapter:
      secrets:
        jws:
          privateKeySecret:
            name: dfsp-jws
            key: private.key
      env:
        INBOUND_MUTUAL_TLS_ENABLED: false
        OUTBOUND_MUTUAL_TLS_ENABLED: false
        VALIDATE_INBOUND_JWS: false
        JWS_SIGN: true
        JWS_SIGN_PUT_PARTIES: true
        ALS_ENDPOINT: %s
        QUOTES_ENDPOINT: %s
        TRANSFERS_ENDPOINT: %s
        TRANSACTION_REQUESTS_ENDPOINT: %s
`

const simulatorPolicy = `
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: dfsp-sandbox-ingress
spec:
  podSelector: {}
  policyTypes: [Ingress]
  ingress:
    - from:
        - podSelector: {}
    - from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: "%s"
      ports:
        - protocol: TCP
          port: 4000
`
