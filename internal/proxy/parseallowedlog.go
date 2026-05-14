package proxy

import (
	"bufio"
	"os"
	"regexp"
	"sort"
	"time"
)

// AllowedDomain is a single FQDN that traversed the proxy successfully,
// with the number of times it appeared in the access log and the most
// recent timestamp seen. The bot path (#79) starts with AllowAll=true so
// operators can mine these counts and tighten the allow-list later.
//
// Only the FQDN is captured — Path / Query / Header values are never
// stored or surfaced so that tokens accidentally embedded in URLs do not
// leak through `symphony proxy-stats` output.
type AllowedDomain struct {
	Domain   string
	Count    int
	LastSeen time.Time
}

// connectLineRE matches tinyproxy CONNECT-level "Established connection"
// log lines, e.g.:
//
//	CONNECT   May 04 15:53:28.958 [149617]: Established connection to host "api.github.com" using file descriptor 8
var connectLineRE = regexp.MustCompile(`Established connection to host "([^"]+)"`)

// requestLineRE matches tinyproxy INFO-level "Request:" log lines that
// carry the destination host before the path is logged, e.g.:
//
//	INFO      May 04 15:53:28.958 [149617]: Request (file descriptor 12): CONNECT example.com:443 HTTP/1.1
//	INFO      May 04 15:53:28.958 [149617]: Request (file descriptor 12): GET https://example.com/foo HTTP/1.1
//
// The capture group extracts the host portion only; the path/query is
// dropped so tokens embedded in URLs never reach the parser's output.
var requestLineRE = regexp.MustCompile(`Request \(file descriptor \d+\): \S+ (?:https?://)?([A-Za-z0-9._-]+)`)

// tinyproxyTimestampRE picks the "Mon DD HH:MM:SS.SSS" prefix tinyproxy
// prepends to every log line. Used to populate AllowedDomain.LastSeen
// without depending on file modification time.
var tinyproxyTimestampRE = regexp.MustCompile(`([A-Z][a-z]{2}) ([ \d]\d) (\d\d:\d\d:\d\d\.\d{3})`)

// ParseAllowedDomains reads the tinyproxy access log at logPath and
// returns the unique FQDNs that traversed the proxy, with their count and
// most recent occurrence. Results are sorted by Count descending then
// Domain ascending. A missing log file is not an error — the slice is
// returned nil so the proxy-stats CLI can report "no data yet" without
// special-casing.
//
// The parser matches two tinyproxy log shapes (see connectLineRE and
// requestLineRE). To avoid double-counting an HTTPS request that emits
// both a CONNECT and a Request line, each line contributes at most one
// increment — whichever pattern matches first.
func ParseAllowedDomains(logPath string) ([]AllowedDomain, error) {
	f, err := os.Open(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	counts := map[string]int{}
	lastSeen := map[string]time.Time{}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		var host string
		if m := connectLineRE.FindStringSubmatch(line); m != nil {
			host = m[1]
		} else if m := requestLineRE.FindStringSubmatch(line); m != nil {
			host = m[1]
		}
		if host == "" {
			continue
		}
		counts[host]++
		if ts, ok := parseTinyproxyTimestamp(line); ok {
			if prev, seen := lastSeen[host]; !seen || ts.After(prev) {
				lastSeen[host] = ts
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	if len(counts) == 0 {
		return nil, nil
	}

	out := make([]AllowedDomain, 0, len(counts))
	for d, c := range counts {
		out = append(out, AllowedDomain{Domain: d, Count: c, LastSeen: lastSeen[d]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Domain < out[j].Domain
	})
	return out, nil
}

// parseTinyproxyTimestamp extracts the "Mon DD HH:MM:SS.SSS" prefix from a
// tinyproxy log line. tinyproxy does not write the year, so we assume the
// current year — fine for "when was this last seen" use cases that span
// at most a few days.
func parseTinyproxyTimestamp(line string) (time.Time, bool) {
	m := tinyproxyTimestampRE.FindStringSubmatch(line)
	if m == nil {
		return time.Time{}, false
	}
	year := time.Now().Year()
	// Go's reference time "Jan _2 15:04:05.000" handles both single-digit
	// day padded with a space ("May  4") and two-digit day ("May 14").
	ts, err := time.Parse("2006 Jan _2 15:04:05.000",
		// re-glue the year onto the timestamp so the parser has all fields
		// in one string.
		formatTimestampYear(year, m[1], m[2], m[3]))
	if err != nil {
		return time.Time{}, false
	}
	return ts, true
}

// formatTimestampYear glues fields back into "YYYY Mon DD HH:MM:SS.SSS"
// without going through fmt.Sprintf so the parseTinyproxyTimestamp hot
// path stays allocation-light when iterating large logs.
func formatTimestampYear(year int, mon, day, hms string) string {
	buf := make([]byte, 0, 4+1+3+1+2+1+12)
	y := [4]byte{
		byte('0' + (year/1000)%10),
		byte('0' + (year/100)%10),
		byte('0' + (year/10)%10),
		byte('0' + year%10),
	}
	buf = append(buf, y[:]...)
	buf = append(buf, ' ')
	buf = append(buf, mon...)
	buf = append(buf, ' ')
	buf = append(buf, day...)
	buf = append(buf, ' ')
	buf = append(buf, hms...)
	return string(buf)
}
