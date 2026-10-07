package docker

import (
	"encoding/json"
	"log"
	"net/http"

	"com.rasul/db"
)

type StoreManagerIPRequestBody struct {
	ManagerIP     string  `json:"managerIp"`
}

func StoreManagerIPController(w http.ResponseWriter, r *http.Request) {

	defer r.Body.Close()

	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	var data StoreManagerIPRequestBody
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	if data.ManagerIP == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	db.InsertIntoManagerDB(data.ManagerIP)
	log.Println("Sawm Manager added.")
	w.WriteHeader(http.StatusCreated)
}