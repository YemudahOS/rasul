package main

import (
	"net/http"

	"github.com/gorilla/mux"
)

func main() {

	app := mux.NewRouter()

	app.HandleFunc("/", func (w http.ResponseWriter, r *http.Request)  {
		
	})


	http.ListenAndServe(":8000", app)

}