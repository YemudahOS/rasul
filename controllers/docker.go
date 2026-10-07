package controllers

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os/exec"

	"com.rasul/db"
	"com.rasul/models"
)


func DockerController(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}

	var payload models.DockerWebhook

	err := json.NewDecoder(r.Body).Decode(&payload)
	if err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}


	log.Println("===================================")
	log.Println("Docker image push detected!")
	log.Println("Repository:", payload.Repository.RepoName)
	log.Println("Tag:", payload.PushData.Tag)
	log.Println("Pusher:", payload.PushData.Pusher)
	log.Println("Repository URL:", payload.Repository.RepoURL)
	log.Println("===================================")

	tags, ok := db.GetFromDB(payload.Repository.RepoName)
	if !ok {
		log.Println("Repo not found")
		return
	}

	for _, tag := range tags {
		if payload.PushData.Tag == tag {

			remoteCommand := "docker compose up /root/docker-compose.yml"

			// ssh into server
			cmd := exec.Command(
				"ssh",
				"root@165.22.124.181",
				remoteCommand,
			)

			out, err := cmd.CombinedOutput()
			if err != nil {
				log.Println(err)
				log.Println("Error accessing server")
				return
			}

			log.Println(string(out))


			// Deploy to the repo server
			result := fmt.Sprintf("Deploying: %s:%s", payload.Repository.RepoName, tag)
			log.Println(result)
			break
		}
	}


	// if payload.PushData.Tag == "stable" {

	// 	// Roll back to stable version

	// 	// Put your deployment logic here.
	// }

	w.WriteHeader(http.StatusOK)
}