package main

import (
	"net/http"

	"com.rasul/controllers"
	"github.com/gorilla/mux"
)

func main() {

	app := mux.NewRouter()

	app.HandleFunc("/api/v1/github-webhook", controllers.GithubController)
	app.HandleFunc("/api/v1/docker-webhook", controllers.DockerController)


	http.ListenAndServe(":8000", app)

}