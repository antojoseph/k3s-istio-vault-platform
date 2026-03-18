package main

import (
	"encoding/json"
	"log"
)

func logStructured(fields map[string]any) {
	encoded, err := json.Marshal(fields)
	if err != nil {
		log.Printf("structured log marshal failed: %v", err)
		return
	}
	log.Print(string(encoded))
}
