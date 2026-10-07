package controllers

import (
	"encoding/json"
	"log"
	"net/http"

	"com.rasul/models"
)

func GithubController(w http.ResponseWriter, r *http.Request) {

	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}

	event := r.Header.Get("X-Github-Event")

	if event != "push" {
		log.Println("Ignoring: ", event)
		w.WriteHeader(http.StatusOK)
		return
	}


	var push models.PushEvent
	if err := json.NewDecoder(r.Body).Decode(&push); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	log.Println("====================================")
	log.Println("GitHub push detected!")
	log.Println("Repository:", push.Repository.FullName)
	log.Println("Branch:", push.Ref)
	log.Println("Pusher:", push.Pusher.Name)
	log.Println("Commit:", push.HeadCommit.ID)
	log.Println("Message:", push.HeadCommit.Message)
	log.Println("Commit URL:", push.HeadCommit.URL)
	log.Println("====================================")

	w.WriteHeader(http.StatusOK)

}