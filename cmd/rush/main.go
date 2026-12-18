// Command rush fires many booking requests for the same table and time at a
// running server, all at once, and reports how many were accepted.
//
//	go run ./cmd/rush -n 100 -url http://localhost:8080
package main

import (
	"bytes"
	"flag"
	"fmt"
	"net/http"
	"sync"
	"time"
)

func main() {
	n := flag.Int("n", 100, "number of people booking at the same moment")
	base := flag.String("url", "http://localhost:8080", "server address")
	table := flag.Int("table", 1, "table id to fight over")
	flag.Parse()

	url := fmt.Sprintf("%s/api/tables/%d/bookings", *base, *table)
	body := `{"name":"player-%d","partySize":2,"start":"2026-12-20T18:00:00+07:00","end":"2026-12-20T21:00:00+07:00"}`

	var mu sync.Mutex
	counts := map[int]int{}
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < *n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			resp, err := http.Post(url, "application/json", bytes.NewBufferString(fmt.Sprintf(body, i)))
			code := 0
			if err == nil {
				code = resp.StatusCode
				resp.Body.Close()
			}
			mu.Lock()
			counts[code]++
			mu.Unlock()
		}(i)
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
