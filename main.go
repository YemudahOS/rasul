package main

import (
	"log"
	"net/http"

	"com.rasul/controllers"
	"com.rasul/docker"
	"github.com/gorilla/mux"
)


func main() {

	app := mux.NewRouter()


	app.HandleFunc("/api/v1/github-webhook", controllers.GithubController)
	app.HandleFunc("/api/v1/docker-webhook", controllers.DockerController)

	app.HandleFunc("/api/v1/store-docker-repo", docker.StoreRepoController)

	log.Println("App started")
	http.ListenAndServe("0.0.0.0:8080", app)

}