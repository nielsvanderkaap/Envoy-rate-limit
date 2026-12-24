// Command fake-llm streams an OpenAI-style SSE response with usage in the last data event.
// Send x-fake-tokens to choose total_tokens (default 400). For testing, the response
// headers report what the backend received from Envoy.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"
)

func main() {
	http.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)

		total := 400
		if v, err := strconv.Atoi(r.Header.Get("x-fake-tokens")); err == nil {
			total = v
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("x-backend-saw-authorization", strconv.FormatBool(r.Header.Get("authorization") != ""))
		w.Header().Set("x-backend-saw-api-key", strconv.FormatBool(r.Header.Get("x-api-key") != ""))
		w.Header().Set("x-backend-saw-bucket", r.Header.Get("x-gw-bucket"))
		w.Header().Set("x-backend-saw-jwt-payload", strconv.FormatBool(r.Header.Get("x-jwt-payload") != ""))
		fl := w.(http.Flusher)

		for _, word := range []string{"Hello", " from", " the", " fake", " model"} {
			fmt.Fprintf(w, "data: {\"model\":%q,\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", body.Model, word)
			fl.Flush()
			time.Sleep(50 * time.Millisecond)
		}
		prompt := total / 4
		fmt.Fprintf(w, "data: {\"model\":%q,\"choices\":[],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":%d,\"total_tokens\":%d}}\n\n", body.Model, prompt, total-prompt, total)
		fmt.Fprint(w, "data: [DONE]\n\n")
		fl.Flush()
	})
	log.Print("fake LLM on :8000")
	log.Fatal(http.ListenAndServe(":8000", nil))
}
