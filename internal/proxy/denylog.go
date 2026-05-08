package proxy

import (
	"bufio"
	"os"
	"regexp"
	"sort"
)

// DeniedDomain is a single denied FQDN with how many times it was rejected
// during the lifetime of the per-item proxy log.
type DeniedDomain struct {
	Domain string
	Count  int
}

// denyLineRE matches tinyproxy's NOTICE line for filter denials, e.g.:
//
//	NOTICE    May 04 15:53:28.958 [149617]: Proxying refused on filtered domain "platform.claude.com"
var denyLineRE = regexp.MustCompile(`Proxying refused on filtered domain "([^"]+)"`)

// ParseDeniedDomains reads logPath and returns the unique FQDNs that tinyproxy
// refused, with their counts, sorted by count descending then domain ascending.
// Domains present in ignore are excluded from the result.
// Returns nil (no error) if the file does not exist or contains no deny lines.
func ParseDeniedDomains(logPath string, ignore []string) ([]DeniedDomain, error) {
	f, err := os.Open(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	ignoreSet := make(map[string]bool, len(ignore))
	for _, d := range ignore {
		ignoreSet[d] = true
	}

	counts := map[string]int{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		m := denyLineRE.FindStringSubmatch(scanner.Text())
		if m == nil {
			continue
		}
		if ignoreSet[m[1]] {
			continue
		}
		counts[m[1]]++
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	if len(counts) == 0 {
		return nil, nil
	}

	out := make([]DeniedDomain, 0, len(counts))
	for d, c := range counts {
		out = append(out, DeniedDomain{Domain: d, Count: c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Domain < out[j].Domain
	})
	return out, nil
}
