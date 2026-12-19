// Command rush fires many booking requests for the same table and time at a
// running server, all at once, and reports how many were accepted.
//
//	go run ./cmd/rush -n 300 -url http://localhost:8080
//
// Booking needs a logged-in account with a verified email, so it logs in
// first (by default as the seeded test customer) and sends every request
// with that session cookie.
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

	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
)

func main() {
	n := flag.Int("n", 300, "number of booking requests sent at the same moment")
	base := flag.String("url", "http://localhost:8080", "server address")
	table := flag.Int("table", 1, "table id to fight over")
	email := flag.String("email", "customer@portal.test", "account to book with")
	password := flag.String("password", "customer-dev-pass", "its password")
	flag.Parse()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	logIn(client, *base, *email, *password)

	url := fmt.Sprintf("%s/api/tables/%d/bookings", *base, *table)
	day := time.Now().In(booking.Bangkok).AddDate(0, 0, 7).Format("2006-01-02")
	body := `{"partySize":2,"start":"` + day + `T18:00:00+07:00","end":"` + day + `T21:00:00+07:00"}`

	var mu sync.Mutex
	counts := map[int]int{}
	netErrs := map[string]int{} // requests that got no HTTP answer at all, by reason
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < *n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			resp, err := client.Post(url, "application/json", bytes.NewBufferString(body))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				netErrs[err.Error()]++
				return
			}
			counts[resp.StatusCode]++
			resp.Body.Close()
		}()
	}

	began := time.Now()
	close(start)
	wg.Wait()

	fmt.Printf("%d requests in %v\n", *n, time.Since(began).Round(time.Millisecond))
	fmt.Printf("  201 accepted : %d\n", counts[http.StatusCreated])
	fmt.Printf("  409 conflict : %d\n", counts[http.StatusConflict])
	for code, c := range counts {
		if code != http.StatusCreated && code != http.StatusConflict {
			fmt.Printf("  %d          : %d\n", code, c)
		}
	}
	for msg, c := range netErrs {
		fmt.Printf("  no answer    : %d (%s)\n", c, msg)
	}
}

func logIn(client *http.Client, base, email, password string) {
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	resp, err := client.Post(base+"/api/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		log.Fatalf("log in: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Fatalf("log in as %s: server answered %s", email, resp.Status)
	}
}
