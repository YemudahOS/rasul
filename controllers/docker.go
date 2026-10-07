package controllers

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os/exec"
	"strings"

	"com.rasul/db"
	"com.rasul/models"
)

type Deployment struct {
	Service       string
	Network       string
	ContainerPort int
	Tags          []string
}

var deployments = map[string]Deployment{
	"yemudah/funds-orange": {
		Service:       "funds-orange",
		Network:       "rasul-network",
		ContainerPort: 8080,
		Tags: []string{
			"1.0.0",
			"1.1.0",
			"1.2.0",
		},
	},

	"yemudah/funds-mtn": {
		Service:       "funds-mtn",
		Network:       "rasul-network",
		ContainerPort: 8080,
		Tags: []string{
			"1.0.0",
			"1.1.0",
		},
	},
}

func DockerController(w http.ResponseWriter, r *http.Request) {

	if r.Method != http.MethodPost {
		http.Error(
			w,
			"POST only",
			http.StatusMethodNotAllowed,
		)
		return
	}

	var payload models.DockerWebhook

	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(
			w,
			"Invalid JSON",
			http.StatusBadRequest,
		)
		return
	}

	repository := payload.Repository.RepoName
	tag := payload.PushData.Tag

	log.Println("===================================")
	log.Println("Docker image push detected!")
	log.Println("Repository:", repository)
	log.Println("Tag:", tag)
	log.Println("Pusher:", payload.PushData.Pusher)
	log.Println("Repository URL:", payload.Repository.RepoURL)
	log.Println("===================================")

	/*
		Find application configuration.
	*/

	deployment, exists := deployments[repository]

	if !exists {

		log.Println(
			"Repository is not configured:",
			repository,
		)

		w.WriteHeader(http.StatusOK)
		return
	}

	/*
		Get Swarm manager.
	*/

	managerIP, ok := db.GetFromManagerDB()

	if !ok {

		log.Println("Manager IP not set")

		http.Error(
			w,
			"Manager IP not configured",
			http.StatusBadRequest,
		)

		return
	}

	/*
		Check allowed versions.
	*/

	if !tagAllowed(tag, deployment.Tags) {

		log.Println(
			"Tag is not configured for deployment:",
			tag,
		)

		w.WriteHeader(http.StatusOK)
		return
	}

	/*
		Make sure overlay network exists.
	*/

	err := ensureSwarmNetwork(
		managerIP,
		deployment.Network,
	)

	if err != nil {

		http.Error(
			w,
			"Unable to create Swarm network",
			http.StatusInternalServerError,
		)

		return
	}

	/*
		Deploy this particular application version.
	*/

	serviceName, err := deployVersion(
		managerIP,
		deployment,
		repository,
		tag,
	)

	if err != nil {

		log.Println(
			"Deployment failed:",
			err,
		)

		http.Error(
			w,
			"Deployment failed",
			http.StatusInternalServerError,
		)

		return
	}

	log.Println("===================================")
	log.Println("Deployment successful")
	log.Println("Repository:", repository)
	log.Println("Version:", tag)
	log.Println("Swarm Service:", serviceName)
	log.Println("Network:", deployment.Network)
	log.Println("===================================")

	w.WriteHeader(http.StatusOK)
}

func tagAllowed(
	tag string,
	tags []string,
) bool {

	for _, allowed := range tags {

		if tag == allowed {
			return true
		}
	}

	return false
}

func buildVersionServiceName(
	service string,
	tag string,
) string {

	version := strings.NewReplacer(
		".", "-",
		"/", "-",
		":", "-",
	).Replace(tag)

	return fmt.Sprintf(
		"%s-v%s",
		service,
		version,
	)
}

func ensureSwarmNetwork(
	managerIP string,
	network string,
) error {

	command := fmt.Sprintf(
		"docker network inspect %s >/dev/null 2>&1 || "+
			"docker network create --driver overlay --attachable %s",
		network,
		network,
	)

	cmd := exec.Command(
		"ssh",
		fmt.Sprintf("root@%s", managerIP),
		command,
	)

	output, err := cmd.CombinedOutput()

	if err != nil {

		log.Println(
			"Network creation failed:",
			string(output),
		)

		return err
	}

	return nil
}

func deployVersion(
	managerIP string,
	deployment Deployment,
	repository string,
	tag string,
) (string, error) {

	image := fmt.Sprintf(
		"%s:%s",
		repository,
		tag,
	)

	serviceName := buildVersionServiceName(
		deployment.Service,
		tag,
	)

	command := fmt.Sprintf(`
if docker service inspect %[1]s >/dev/null 2>&1; then

	docker service update \
		--with-registry-auth \
		--image %[2]s \
		%[1]s

else

	docker service create \
		--name %[1]s \
		--network %[3]s \
		--with-registry-auth \
		--replicas 1 \
		%[2]s

fi`,
		serviceName,
		image,
		deployment.Network,
	)

	cmd := exec.Command(
		"ssh",
		fmt.Sprintf("root@%s", managerIP),
		command,
	)

	output, err := cmd.CombinedOutput()

	log.Println(string(output))

	if err != nil {
		return "", err
	}

	return serviceName, nil
}