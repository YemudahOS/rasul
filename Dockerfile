FROM node:22-alpine AS frontend
RUN apk add --no-cache make
WORKDIR /src
COPY Makefile ./
COPY app/rasul/ ./app/rasul/
RUN make build-app
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY main.go ./
COPY internal ./internal
COPY models ./models
COPY Makefile ./
RUN apk add --no-cache make && make build-backend
FROM alpine:3.22
RUN apk add --no-cache make tini openssh-client sshpass ca-certificates && adduser -D -u 10001 rasul && mkdir -p /data/state && chown rasul:rasul /data /data/state
COPY --from=build /src/bin/rasul /data/bin/rasul
COPY --from=frontend /src/app/rasul/dist /data/app/rasul/dist
COPY Makefile /data/Makefile
COPY rasul.production.example.json /data/rasul.production.example.json
WORKDIR /data
ENV RASUL_CONFIG=/data/state/rasul.json \
    RASUL_TOKEN_FILE=/data/state/tokens.json \
    RASUL_ROOT_PASSWORD_FILE=/data/state/root-password.txt \
    RASUL_ARGS="-state /data/state/routes.json -listen :8080"
USER rasul
EXPOSE 8080
# Forward stop signals to make and its backend process; reap child processes.
ENTRYPOINT ["tini", "-g", "--"]
CMD ["make", "run-prod"]
