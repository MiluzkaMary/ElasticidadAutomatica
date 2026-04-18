package main

import (
	"embed"
	"io/fs"
	"log"
	"net/http"
	"os/exec"
)

//go:embed static/*
var embeddedStatic embed.FS

func main() {
	if err := LoadConfig("config.json"); err != nil {
		log.Fatalf("error loading config: %v", err)
	}

	StartMonitor()
	StartAutoscaler()

	RegisterHandlers(http.DefaultServeMux)

	staticSub, err := fs.Sub(embeddedStatic, "static")
	if err != nil {
		log.Fatalf("error preparing embedded static files: %v", err)
	}
	http.Handle("/", http.FileServer(http.FS(staticSub)))

	_ = exec.Command("cmd", "/c", "start", "http://localhost:9090").Start()

	log.Println("CloudManager running at http://localhost:9090")
	log.Fatal(http.ListenAndServe(":9090", nil))
}
