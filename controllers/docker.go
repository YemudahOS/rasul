package controllers

import (
	"encoding/json"
	"log"
	"net/http"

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

	// Example: deploy only when latest is pushed
	if payload.PushData.Tag == "latest" {

		log.Println("Latest image pushed!")
		log.Println("Starting deployment...")

		// Put your deployment logic here.
	}

	w.WriteHeader(http.StatusOK)
}