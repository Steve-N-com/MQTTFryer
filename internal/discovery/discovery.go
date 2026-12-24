package discovery

import (
	"context"
	"net"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/grandcat/zeroconf"
)

type Candidate struct {
	Host   string `json:"host"`
	Model  string `json:"model"`
	Scheme string `json:"scheme"`
	Port   int    `json:"port"`
}

var patterns = regexp.MustCompile(`(?i)\b(?:HD9[0-9]{2}[0-9X]|NA[0-9]{3})\b`)

func candidate(e *zeroconf.ServiceEntry, scheme string) (Candidate, bool) {
	name := strings.ReplaceAll(e.Instance+" "+strings.Join(e.Text, " "), "_", " ")
	model := patterns.FindString(name)
	if model == "" || e.Port < 1 || e.Port > 65535 {
		return Candidate{}, false
	}
	for _, ip := range e.AddrIPv4 {
		if ip.IsGlobalUnicast() && !ip.IsLoopback() {
			return Candidate{Host: ip.String(), Model: strings.ToUpper(model), Scheme: scheme, Port: e.Port}, true
		}
	}
	for _, ip := range e.AddrIPv6 {
		if ip.IsGlobalUnicast() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			return Candidate{Host: ip.String(), Model: strings.ToUpper(model), Scheme: scheme, Port: e.Port}, true
		}
	}
	return Candidate{}, false
}
func Scan(ctx context.Context) ([]Candidate, error) {
	var wg sync.WaitGroup
	var mu sync.Mutex
	results := map[Candidate]bool{}
	successes := 0
	var lastErr error
	for _, scheme := range []string{"http", "https"} {
		wg.Add(1)
		go func(scheme string) {
			defer wg.Done()
			resolver, e := zeroconf.NewResolver(zeroconf.SelectIPTraffic(zeroconf.IPv4AndIPv6))
			if e != nil {
				mu.Lock()
				lastErr = e
				mu.Unlock()
				return
			}
			entries := make(chan *zeroconf.ServiceEntry)
			if e = resolver.Browse(ctx, "_"+scheme+"._tcp", "local.", entries); e != nil {
				mu.Lock()
				lastErr = e
				mu.Unlock()
				return
			}
			mu.Lock()
			successes++
			mu.Unlock()
			for {
				select {
				case <-ctx.Done():
					return
				case entry, ok := <-entries:
					if !ok {
						return
					}
					if entry != nil {
						if d, ok := candidate(entry, scheme); ok && net.ParseIP(d.Host) != nil {
							mu.Lock()
							results[d] = true
							mu.Unlock()
						}
					}
				}
			}
		}(scheme)
	}
	wg.Wait()
	out := []Candidate{}
	for c := range results {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		return out[i].Scheme < out[j].Scheme
	})
	if successes == 0 {
		return nil, lastErr
	}
	return out, nil
}
