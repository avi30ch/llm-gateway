package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

func main() {
	url := flag.String("url", "http://localhost:8080/v1/chat/completions", "target URL")
	apiKey := flag.String("key", "", "API key, empty for unauthenticated mock provider")
	n := flag.Int("n", 400, "total requests")
	c := flag.Int("c", 20, "concurrency")
	unique := flag.Bool("unique", true, "use a unique prompt per request")
	model := flag.String("model", "gpt-4o-mini", "model alias")
	flag.Parse()

	client := &http.Client{Timeout: 15 * time.Second}
	var okCount, errCount atomic.Int64
	latencies := make([]time.Duration, 0, *n)
	var mu sync.Mutex

	jobs := make(chan int, *n)
	for i := 0; i < *n; i++ {
		jobs <- i
	}
	close(jobs)

	start := time.Now()
	var wg sync.WaitGroup
	wg.Add(*c)
	for w := 0; w < *c; w++ {
		go func() {
			defer wg.Done()
			for i := range jobs {
				prompt := "benchmark prompt"
				if *unique {
					prompt = fmt.Sprintf("benchmark prompt %d", i)
				}
				body, _ := json.Marshal(map[string]any{
					"model": *model,
					"messages": []map[string]string{
						{"role": "user", "content": prompt},
					},
					"max_tokens": 32,
				})
				req, _ := http.NewRequest(http.MethodPost, *url, bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				if *apiKey != "" {
					req.Header.Set("Authorization", "Bearer "+*apiKey)
				}
				t0 := time.Now()
				resp, err := client.Do(req)
				elapsed := time.Since(t0)
				if err != nil {
					errCount.Add(1)
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != 200 {
					errCount.Add(1)
					continue
				}
				okCount.Add(1)
				mu.Lock()
				latencies = append(latencies, elapsed)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	total := time.Since(start)

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p50 := percentile(latencies, 0.50)
	p95 := percentile(latencies, 0.95)
	p99 := percentile(latencies, 0.99)
	rps := float64(okCount.Load()) / total.Seconds()

	fmt.Printf("url=%s\n", *url)
	fmt.Printf("ok=%d errors=%d duration=%s\n", okCount.Load(), errCount.Load(), total.Truncate(time.Millisecond))
	fmt.Printf("throughput=%.1f req/s\n", rps)
	fmt.Printf("p50=%s p95=%s p99=%s\n", p50.Truncate(time.Microsecond), p95.Truncate(time.Microsecond), p99.Truncate(time.Microsecond))
	if errCount.Load() > 0 {
		os.Exit(1)
	}
}

func percentile(vals []time.Duration, p float64) time.Duration {
	if len(vals) == 0 {
		return 0
	}
	idx := int(float64(len(vals)-1) * p)
	return vals[idx]
}
