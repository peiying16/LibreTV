package main

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var adURLPattern = regexp.MustCompile(`(?i)adjump|advert|/ads?/`)

type hlsGroup struct {
	start    int
	end      int
	discLine int
	seconds  float64
	prefixes []string
	rawURLs  []string
}

func segmentOriginPrefix(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, descriptor) {
		vals, err := url.ParseQuery(strings.TrimPrefix(raw, descriptor))
		if err != nil {
			return ""
		}
		raw = vals.Get("url")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	parts := make([]string, 0, 4)
	for _, p := range strings.Split(u.Path, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	var dirs []string
	if len(parts) > 1 {
		dirs = parts[:len(parts)-1]
	}
	if len(dirs) > 2 {
		dirs = dirs[:2]
	}
	base := scheme + "://" + strings.ToLower(u.Host)
	if len(dirs) == 0 {
		return base
	}
	return base + "/" + strings.Join(dirs, "/")
}

func isSegmentLine(trimmed string) bool {
	return trimmed != "" && !strings.HasPrefix(trimmed, "#")
}

func isPreservedTagInAdGroup(trimmed string) bool {
	return strings.HasPrefix(trimmed, "#EXT-X-KEY:") ||
		strings.HasPrefix(trimmed, "#EXT-X-MAP:") ||
		trimmed == "#EXT-X-ENDLIST"
}

func parseExtInfDuration(trimmed string) float64 {
	if !strings.HasPrefix(trimmed, "#EXTINF:") {
		return 0
	}
	rest := strings.TrimPrefix(trimmed, "#EXTINF:")
	if comma := strings.IndexByte(rest, ','); comma >= 0 {
		rest = rest[:comma]
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(rest), 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func filterAds(playlist string) string {
	if playlist == "" || !strings.Contains(playlist, "#EXT-X-DISCONTINUITY") || strings.Contains(playlist, "#EXT-X-STREAM-INF") {
		return playlist
	}
	lines := strings.Split(playlist, "\n")
	var discIdx []int
	for i, line := range lines {
		if strings.TrimSpace(line) == "#EXT-X-DISCONTINUITY" {
			discIdx = append(discIdx, i)
		}
	}
	if len(discIdx) == 0 {
		return playlist
	}

	bounds := make([]int, 0, len(discIdx)+2)
	bounds = append(bounds, 0)
	bounds = append(bounds, discIdx...)
	bounds = append(bounds, len(lines))

	groups := make([]hlsGroup, 0, len(bounds)-1)
	prefixDur := map[string]float64{}
	totalDur := 0.0

	for k := 0; k < len(bounds)-1; k++ {
		start := 0
		discLine := -1
		if k > 0 {
			start = bounds[k] + 1
			discLine = bounds[k]
		}
		end := bounds[k+1]
		g := hlsGroup{start: start, end: end, discLine: discLine}
		var pendingDur float64
		for i := start; i < end; i++ {
			t := strings.TrimSpace(lines[i])
			if strings.HasPrefix(t, "#EXTINF:") {
				pendingDur = parseExtInfDuration(t)
			} else if isSegmentLine(t) {
				g.seconds += pendingDur
				pendingDur = 0
				g.rawURLs = append(g.rawURLs, t)
				g.prefixes = append(g.prefixes, segmentOriginPrefix(t))
			}
		}
		totalDur += g.seconds
		if len(g.prefixes) > 0 && g.prefixes[0] != "" {
			same := true
			for _, p := range g.prefixes[1:] {
				if p != g.prefixes[0] {
					same = false
					break
				}
			}
			if same {
				prefixDur[g.prefixes[0]] += g.seconds
			}
		}
		groups = append(groups, g)
	}

	mainPrefix := ""
	mainDur := 0.0
	for pref, dur := range prefixDur {
		if dur > mainDur {
			mainDur = dur
			mainPrefix = pref
		}
	}
	if totalDur <= 0 || mainDur < totalDur*0.5 {
		mainPrefix = ""
	}

	drop := make([]bool, len(lines))
	changed := false
	for _, g := range groups {
		if len(g.rawURLs) == 0 {
			continue
		}
		allKeyword := true
		for _, u := range g.rawURLs {
			if !adURLPattern.MatchString(u) {
				allKeyword = false
				break
			}
		}
		allForeign := mainPrefix != "" && g.seconds > 0 && g.seconds <= 60
		if allForeign {
			for _, p := range g.prefixes {
				if p == "" || p == mainPrefix {
					allForeign = false
					break
				}
			}
		}
		if !allKeyword && !allForeign {
			continue
		}
		changed = true
		if g.discLine >= 0 {
			drop[g.discLine] = true
		}
		for i := g.start; i < g.end; i++ {
			t := strings.TrimSpace(lines[i])
			if isPreservedTagInAdGroup(t) {
				continue
			}
			drop[i] = true
		}
	}

	if !changed {
		return playlist
	}

	kept := make([]string, 0, len(lines))
	for i, line := range lines {
		if !drop[i] {
			kept = append(kept, line)
		}
	}

	firstSeg, lastSeg := -1, -1
	for i, line := range kept {
		if isSegmentLine(strings.TrimSpace(line)) {
			if firstSeg < 0 {
				firstSeg = i
			}
			lastSeg = i
		}
	}
	if firstSeg < 0 {
		return playlist
	}

	out := make([]string, 0, len(kept))
	for i, line := range kept {
		if strings.TrimSpace(line) == "#EXT-X-DISCONTINUITY" && (i < firstSeg || i > lastSeg) {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
