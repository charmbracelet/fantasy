package main

import (
	"net/http"
	"os"
)

func main() {
	resp, err := http.Post(os.Args[1], "application/json", os.Stdin)
	if err == nil {
		resp.Body.Close()
	}
}
