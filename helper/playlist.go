package main

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Parsing HLS playlists: just what is needed to choose the quality and to start from the right place.

const (
	maxWidth  = 1920
	maxHeight = 1088 // 1080p is sometimes recorded with a margin up to a whole block
	maxFPS    = 61
)

var (
	errEncrypted = because("videoEncrypted", "the video is encrypted")
	errNoVariant = because("noVariant", "no H.264 and AAC variant up to 1080p60")
)

type playlist struct {
	variants  []variant // only a master playlist has them
	audio     []rendition
	encrypted bool

	segments []segment
	total    float64 // s, the sum of the segment lengths
	target   string  // EXT-X-TARGETDURATION
	ended    bool    // a recording: there will be no new segments
}

type variant struct {
	url           string
	codecs        string
	audio         string // audio group
	width, height int
	fps           float64
	bandwidth     int
}

type rendition struct {
	group, url, language string
	isDefault            bool
}

type segment struct {
	url, duration string
	start         float64 // s from the start of the recording
	byteRange     string
	initMap       string // the EXT-X-MAP line with a full address
	discontinuity bool
}

var attributeRe = regexp.MustCompile(`([A-Z0-9-]+)=("[^"]*"|[^,]*)`)

func attributes(s string) map[string]string {
	found := map[string]string{}
	for _, m := range attributeRe.FindAllStringSubmatch(s, -1) {
		found[m[1]] = strings.Trim(m[2], `"`)
	}
	return found
}

func parsePlaylist(base *url.URL, text string) (*playlist, error) {
	lines := strings.Split(strings.TrimPrefix(text, "\ufeff"), "\n")
	if !strings.HasPrefix(lines[0], "#EXTM3U") {
		return nil, because("notPlaylist", "the server did not return a playlist")
	}
	p := &playlist{}
	var err error
	resolve := func(ref string) string {
		u, e := base.Parse(ref)
		if e != nil || !isWebAddress(u.String()) {
			err = because("badPlaylistAddress", "wrong address in the playlist")
			return ""
		}
		return u.String()
	}
	var next segment
	var stream *variant
	nextByte := 0 // where an EXT-X-BYTERANGE without an offset goes on from
	for _, line := range lines {
		line = strings.TrimSpace(line)
		tag, value, _ := strings.Cut(line, ":")
		switch {
		case line == "":
		case tag == "#EXT-X-STREAM-INF":
			a := attributes(value)
			stream = &variant{codecs: a["CODECS"], audio: a["AUDIO"]}
			w, h, _ := strings.Cut(a["RESOLUTION"], "x")
			stream.width, _ = strconv.Atoi(w)
			stream.height, _ = strconv.Atoi(h)
			stream.fps, _ = strconv.ParseFloat(a["FRAME-RATE"], 64)
			stream.bandwidth, _ = strconv.Atoi(a["BANDWIDTH"])
		case tag == "#EXT-X-MEDIA":
			a := attributes(value)
			if a["TYPE"] != "AUDIO" {
				continue
			}
			r := rendition{group: a["GROUP-ID"], language: a["LANGUAGE"], isDefault: a["DEFAULT"] == "YES"}
			if a["URI"] != "" { // without an address the sound is together with the video
				r.url = resolve(a["URI"])
			}
			p.audio = append(p.audio, r)
		case tag == "#EXT-X-KEY" || tag == "#EXT-X-SESSION-KEY":
			p.encrypted = p.encrypted || attributes(value)["METHOD"] != "NONE"
		case tag == "#EXT-X-TARGETDURATION":
			p.target = value
		case tag == "#EXT-X-ENDLIST":
			p.ended = true
		case tag == "#EXT-X-DISCONTINUITY":
			next.discontinuity = true
		case tag == "#EXT-X-BYTERANGE":
			next.byteRange = value
		case tag == "#EXT-X-MAP":
			a := attributes(value)
			next.initMap = fmt.Sprintf(`#EXT-X-MAP:URI="%s"`, resolve(a["URI"]))
			if r := a["BYTERANGE"]; r != "" {
				next.initMap += fmt.Sprintf(`,BYTERANGE="%s"`, r)
			}
		case tag == "#EXTINF":
			next.duration, _, _ = strings.Cut(value, ",")
		case strings.HasPrefix(line, "#"):
		case stream != nil:
			stream.url = resolve(line)
			p.variants = append(p.variants, *stream)
			stream = nil
		default:
			next.url = resolve(line)
			if next.byteRange != "" {
				size, offset, explicit := strings.Cut(next.byteRange, "@")
				n, _ := strconv.Atoi(size)
				if explicit {
					nextByte, _ = strconv.Atoi(offset)
				}
				next.byteRange = fmt.Sprintf("%d@%d", n, nextByte)
				nextByte += n
			}
			next.start = p.total
			d, _ := strconv.ParseFloat(next.duration, 64)
			p.total += d
			p.segments = append(p.segments, next)
			next = segment{initMap: next.initMap}
		}
		if err != nil {
			return nil, err
		}
	}
	if len(p.variants) == 0 && len(p.segments) == 0 {
		return nil, because("emptyPlaylist", "the playlist is empty")
	}
	return p, nil
}

func (p *playlist) isMaster() bool { return len(p.variants) > 0 }

// has: the playlist contains this segment, variant or audio track.
func (p *playlist) has(address string) bool {
	return slices.ContainsFunc(p.segments, func(s segment) bool { return s.url == address }) ||
		slices.ContainsFunc(p.variants, func(v variant) bool { return v.url == address }) ||
		slices.ContainsFunc(p.audio, func(r rendition) bool { return r.url == address })
}

// choose picks the variant the player plays now: by the address of its playlist or, if the site
// gives out new addresses every time, by the frame size. If the TV cannot play that variant,
// takes the best suitable one not above it.
func (p *playlist) choose(playing string, width, height int) (variant, error) {
	limit := variant{width: width, height: height}
	for _, v := range p.variants {
		if v.url == playing {
			if playable(v) {
				return v, nil
			}
			limit = v
		}
	}
	var best *variant
	sized := slices.ContainsFunc(p.variants, func(v variant) bool { return v.width > 0 })
	if sized && limit.width == 0 || !sized && limit.bandwidth == 0 {
		return variant{}, because("unknownQuality", "cannot tell the quality the player uses")
	}
	for i, v := range p.variants {
		if !playable(v) ||
			// The size on the page and in the playlist may differ by a few pixels.
			sized && v.width*v.height > limit.width*limit.height*102/100 ||
			!sized && v.bandwidth > limit.bandwidth {
			continue
		}
		if best == nil || slices.Compare(v.rank(), best.rank()) > 0 {
			best = &p.variants[i]
		}
	}
	if best == nil {
		return variant{}, errNoVariant
	}
	return *best, nil
}

func (v variant) rank() []int { return []int{v.width * v.height, int(v.fps + 0.5), v.bandwidth} }

func playable(v variant) bool {
	if v.width > maxWidth || v.height > maxHeight || v.fps > maxFPS {
		return false
	}
	// Without CODECS the ffmpeg check before the show decides.
	for codec := range strings.SplitSeq(strings.ToLower(v.codecs), ",") {
		codec = strings.TrimSpace(codec)
		switch {
		case codec == "", strings.HasPrefix(codec, "mp4a.40."):
		case strings.HasPrefix(codec, "avc1."), strings.HasPrefix(codec, "avc3."):
		default:
			return false
		}
	}
	return true
}

// soundtrack picks a separate audio track; an empty string: the sound is together with the video.
// First the one the page loaded, then by language and DEFAULT.
func (p *playlist) soundtrack(v variant, loaded, languages []string) string {
	var group []rendition
	for _, r := range p.audio {
		if v.audio != "" && r.group == v.audio {
			group = append(group, r)
		}
	}
	if len(group) == 0 {
		return ""
	}
	for _, address := range loaded {
		for _, r := range p.audio {
			if r.url == "" || r.url != address {
				continue
			}
			// The page could have taken the same language from a group of another quality.
			for _, same := range group {
				if same.url == r.url || same.language == r.language && r.language != "" {
					return same.url
				}
			}
		}
	}
	score := func(r rendition) int {
		n := 0
		if slices.ContainsFunc(languages, func(l string) bool { return sameLanguage(l, r.language) }) {
			n = 2
		}
		if r.isDefault {
			n++
		}
		return n
	}
	best := group[0]
	for _, r := range group[1:] {
		if score(r) > score(best) {
			best = r
		}
	}
	return best.url
}

func sameLanguage(a, b string) bool {
	a, _, _ = strings.Cut(strings.ToLower(a), "-")
	b, _, _ = strings.Cut(strings.ToLower(b), "-")
	return a != "" && a == b
}

// at finds the segment that place falls into.
func (p *playlist) at(place float64) int {
	i := 0
	for i+1 < len(p.segments) && p.segments[i+1].start <= place {
		i++
	}
	return i
}

// from builds a playlist of the recording starting with segment first. This way ffmpeg starts from the right
// place by itself: its own seeking spoils the video on playlists with fMP4.
func (p *playlist) from(first int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%s\n#EXT-X-PLAYLIST-TYPE:VOD\n", p.target)
	initMap := ""
	for i, s := range p.segments[first:] {
		if s.discontinuity && i > 0 {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		if s.initMap != initMap {
			initMap = s.initMap
			b.WriteString(initMap + "\n")
		}
		fmt.Fprintf(&b, "#EXTINF:%s,\n", s.duration)
		if s.byteRange != "" {
			fmt.Fprintf(&b, "#EXT-X-BYTERANGE:%s\n", s.byteRange)
		}
		b.WriteString(s.url + "\n")
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

// masterFor builds a master playlist from one video and a separate audio track, if there is one.
func masterFor(video, audio string) string {
	if audio == "" {
		return fmt.Sprintf("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\n%s\n", video)
	}
	return fmt.Sprintf("#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"a\",DEFAULT=YES,AUTOSELECT=YES,URI=\"%s\"\n"+
		"#EXT-X-STREAM-INF:BANDWIDTH=1,AUDIO=\"a\"\n%s\n", audio, video)
}
