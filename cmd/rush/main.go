// Command rush fires many booking requests for the same table and time at a
// running server, all at once, and reports how many were accepted.
//
//	go run ./cmd/rush -n 300 -url http://localhost:8080
//
// Booking needs a login, so it first signs up a throwaway customer account
// and sends every request with that account's session cookie.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/http/cookiejar"
	"sync"
	"time"
)

func main() {
	n := flag.Int("n", 300, "number of booking requests sent at the same moment")
	base := flag.String("url", "http://localhost:8080", "server address")
	table := flag.Int("table", 1, "table id to fight over")
	flag.Parse()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	signUp(client, *base)

	url := fmt.Sprintf("%s/api/tables/%d/bookings", *base, *table)
	body := `{"partySize":2,"start":"2026-12-20T18:00:00+07:00","end":"2026-12-20T21:00:00+07:00"}`

	var mu sync.Mutex
	counts := map[int]int{}
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < *n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			resp, err := client.Post(url, "application/json", bytes.NewBufferString(body))
			code := 0
			if err == nil {
				code = resp.StatusCode
				resp.Body.Close()
			}
			mu.Lock()
			counts[code]++
			mu.Unlock()
		}()
	}

	began := time.Now()
	close(start)
	wg.Wait()

	fmt.Printf("%d requests in %v\n", *n, time.Since(began).Round(time.Millisecond))
	fmt.Printf("  201 accepted : %d\n", counts[http.StatusCreated])
	fmt.Printf("  409 conflict : %d\n", counts[http.StatusConflict])
	if other := *n - counts[http.StatusCreated] - counts[http.StatusConflict]; other > 0 {
		fmt.Printf("  other/failed : %d %v\n", other, counts)
	}
}

func signUp(client *http.Client, base string) {
	account, _ := json.Marshal(map[string]string{
		"email":       fmt.Sprintf("rush-%d@portal.test", time.Now().UnixNano()),
		"password":    "rush-tool-password",
		"displayName": "rush tool",
	})
	resp, err := client.Post(base+"/api/auth/register", "application/json", bytes.NewReader(account))
	if err != nil {
		log.Fatalf("sign up: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		log.Fatalf("sign up: server answered %s", resp.Status)
	}
}
