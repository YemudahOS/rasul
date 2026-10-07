package docker

import (
	"encoding/json"
	"log"
	"net/http"

	"com.rasul/db"
)

type StoreRepoRequestBody struct {
	RepoName     string  `json:"repoName"`
	RepoTag      string  `json:"repoTag"`
}

func StoreRepoController(w http.ResponseWriter, r *http.Request) {

	defer r.Body.Close()

	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	var data StoreRepoRequestBody
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	if data.RepoName == "" && data.RepoTag == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	db.InsertIntoDB(data.RepoName, data.RepoTag)
	log.Println("New Docker repository added.")
	w.WriteHeader(http.StatusCreated)
}