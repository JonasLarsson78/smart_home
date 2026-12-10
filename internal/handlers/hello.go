package handlers

import "net/http"

type helloResponse struct {
	Message string `json:"message"`
}

// Hello handles GET /hello. An optional ?name= query parameter personalises the greeting.
func Hello(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		name = "world"
	}
	writeJSON(w, http.StatusOK, helloResponse{Message: "Hello, " + name + "!"})
}
