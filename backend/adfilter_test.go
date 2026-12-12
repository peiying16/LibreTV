package main

import (
	"fmt"
	"strings"
	"testing"
)

func buildSegments(prefix string, count int, dur float64) []string {
	out := make([]string, 0, count*2)
	for i := 0; i < count; i++ {
		out = append(out, fmt.Sprintf("#EXTINF:%.2f,", dur), fmt.Sprintf("%s/seg%03d.ts", prefix, i))
	}
	return out
}

func TestFilterAdsMultiDiscontinuityForeignMidAndPostRoll(t *testing.T) {
	lines := []string{
		"#EXTM3U",
		"#EXT-X-VERSION:3",
		"#EXT-X-TARGETDURATION:6",
	}
	// Main movie split across multiple 40s blocks (like 惊蛰无声), with 17.57s foreign ads
	for b := 0; b < 4; b++ {
		if b > 0 {
			lines = append(lines, "#EXT-X-DISCONTINUITY")
		}
		lines = append(lines, buildSegments(fmt.Sprintf("https://bf.modujx11.com/20260522/I9mznwSZ/1056kb/hls/b%d", b), 10, 4.0)...)
	}
	lines = append(lines, "#EXT-X-DISCONTINUITY")
	lines = append(lines, buildSegments("https://bf.modujx15.com/20261119/40ymQkns/10137kb/hls", 9, 1.95)...)
	lines = append(lines, "#EXT-X-DISCONTINUITY")
	lines = append(lines, buildSegments("https://bf.modujx11.com/20260522/I9mznwSZ/1056kb/hls/b4", 10, 4.0)...)
	lines = append(lines, "#EXT-X-DISCONTINUITY")
	lines = append(lines, buildSegments("https://bf.modujx15.com/20261119/40ymQkns/10137kb/hls", 9, 1.95)...)
	lines = append(lines, "#EXT-X-ENDLIST")

	out := filterAds(strings.Join(lines, "\n"))
	if strings.Contains(out, "40ymQkns") {
		t.Fatal("foreign mid/post-roll ads were not stripped")
	}
	if !strings.Contains(out, "I9mznwSZ") || !strings.Contains(out, "#EXT-X-ENDLIST") {
		t.Fatal("main content or ENDLIST missing")
	}
	// Ensure no trailing DISCONTINUITY before ENDLIST
	trimmedLines := strings.Split(strings.TrimSpace(out), "\n")
	if trimmedLines[len(trimmedLines)-2] == "#EXT-X-DISCONTINUITY" {
		t.Fatalf("trailing DISCONTINUITY left before ENDLIST:\n%s", out)
	}
}

func TestFilterAdsLongMainWithForeignMidAndPostRoll(t *testing.T) {
	lines := []string{"#EXTM3U", "#EXT-X-TARGETDURATION:6"}
	lines = append(lines, buildSegments("https://bf.modujx17.com/20261102/1IHDNXhl/1296kb/hls", 60, 3.0)...)
	lines = append(lines, "#EXT-X-DISCONTINUITY")
	lines = append(lines, buildSegments("https://play.modujx17.com/20261119/scO5af3x/10137kb/hls", 6, 2.94)...)
	lines = append(lines, "#EXT-X-DISCONTINUITY")
	lines = append(lines, buildSegments("https://bf.modujx17.com/20261102/1IHDNXhl/1296kb/hls", 80, 3.0)...)
	lines = append(lines, "#EXT-X-DISCONTINUITY")
	lines = append(lines, buildSegments("https://play.modujx17.com/20261119/scO5af3x/10137kb/hls", 6, 2.94)...)
	lines = append(lines, "#EXT-X-ENDLIST")

	out := filterAds(strings.Join(lines, "\n"))
	if strings.Contains(out, "scO5af3x") {
		t.Fatal("ad segments remained")
	}
	if strings.Count(out, "#EXT-X-DISCONTINUITY") != 1 {
		t.Fatalf("expected 1 boundary DISCONTINUITY, got %d", strings.Count(out, "#EXT-X-DISCONTINUITY"))
	}
	if !strings.Contains(out, "#EXT-X-ENDLIST") {
		t.Fatal("ENDLIST missing")
	}
}

func TestFilterAdsSamePrefixPseudoDiscontinuityUntouched(t *testing.T) {
	lines := []string{"#EXTM3U", "#EXT-X-TARGETDURATION:4"}
	for b := 0; b < 50; b++ {
		if b > 0 {
			lines = append(lines, "#EXT-X-DISCONTINUITY")
		}
		lines = append(lines, buildSegments(fmt.Sprintf("https://v13.wsyzyts.vip/202611/07/TBSttNCVya27/video/2000k_1080/hls"), 4, 2.0)...)
	}
	lines = append(lines, "#EXT-X-ENDLIST")
	raw := strings.Join(lines, "\n")
	if got := filterAds(raw); got != raw {
		t.Fatal("same-prefix pseudo-discontinuity playlist was modified")
	}
}

func TestFilterAdsWrappedDescriptorAndPreservedTags(t *testing.T) {
	lines := []string{"#EXTM3U", "#EXT-X-TARGETDURATION:6"}
	lines = append(lines, buildSegments("https://vod1.maowushi.com/20261129/DOCXe70f/hls", 40, 3.0)...)
	lines = append(lines,
		"#EXT-X-DISCONTINUITY",
		`#EXT-X-KEY:METHOD=AES-128,URI="https://vod.360zyx.vip/key"`,
		`#EXT-X-MAP:URI="https://vod.360zyx.vip/init.mp4"`,
		"#EXTINF:4.40,",
		descriptor+"url=https%3A%2F%2Fvod.360zyx.vip%2F20261119%2FODbur2pn%2Fhls%2Fa.ts&key=k&iv=0x1",
		"#EXTINF:4.40,",
		descriptor+"url=https%3A%2F%2Fvod.360zyx.vip%2F20261119%2FODbur2pn%2Fhls%2Fb.ts&key=k&iv=0x2",
		"#EXT-X-DISCONTINUITY",
	)
	lines = append(lines, buildSegments("https://vod1.maowushi.com/20261129/DOCXe70f/hls", 40, 3.0)...)
	lines = append(lines, "#EXT-X-ENDLIST")

	out := filterAds(strings.Join(lines, "\n"))
	if strings.Contains(out, "ODbur2pn") {
		t.Fatal("descriptor-wrapped foreign ad was not stripped")
	}
	if !strings.Contains(out, "#EXT-X-KEY:") || !strings.Contains(out, "#EXT-X-MAP:") {
		t.Fatal("EXT-X-KEY or EXT-X-MAP was dropped")
	}
}

func TestFilterAdsMasterPlaylistUntouched(t *testing.T) {
	master := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000000\nhttps://example.com/index.m3u8\n#EXT-X-DISCONTINUITY"
	if got := filterAds(master); got != master {
		t.Fatal("master playlist should remain untouched")
	}
}
