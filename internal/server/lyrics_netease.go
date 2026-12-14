package server

import (
	"context"
	"crypto/aes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	neteaseEAPIKey   = "e82ckenh8dichen8"
	neteaseUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"
	neteaseReferer   = "https://music.163.com/"
	neteaseOrigin    = "https://music.163.com"
	neteaseCookie    = "os=pc; appver=3.0.18.203152;"
)

var (
	yrcLineStamp        = regexp.MustCompile(`^\[(\d+),(\d+)\](.*)$`)
	yrcWordMarker       = regexp.MustCompile(`\((\d+),(\d+),\d+\)`)
	neteaseCreditPrefix = regexp.MustCompile(
		`^(?:作词|作曲|编曲|词|曲|词曲|作词作曲|制作人?|音乐制作人|联合制作人|出品人?|出品方|联合出品|监制|音乐总监|总监|混音师?|母带(?:处理|后期|工程师)?|录音(?:师|棚|室)?|配唱制作人|人声录音|木?电?吉他|贝斯|架子?鼓|键盘|钢琴|合成器|弦乐(?:编写|团)?|大小?提琴|萨克斯|小号|合?和[声音]|伴唱|音乐?统筹|策划|企划|宣传|营销|发行|推广|版权|特别?鸣谢|演唱|歌手|原唱|翻唱|演奏|器乐|封面|设计|文案|歌词编辑|翻译|校对|OP|SP|ISRC|MIDI)\s*[:：]` +
			`|(?i)^(?:lyricist|lyrics?|composer|arranger|arrangement|(?:executive |co-|vocal )?producer|mixing|mixed|mix engineer|mastering|mastered|recording|recorded|guitar|bass|drums|piano|keyboard|synth(?:hesizer)?|strings|backing vocals|vocals?|vocalist|harmony|coordinator|planner|publisher|distributor|credits|special thanks|title|artist|singer|music|words)\s*[:：]` +
			`|(?i)^(?:lyrics|written|composed|arranged|produced|mixed|mastered|recorded|sung|performed|music|words)\s+by(?:\s*[:：]|\s+\S)`,
	)
)

func eapiEncrypt(signPath string, payload any) (string, error) {
	rawJSON, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	msg := "nobody" + signPath + "use" + string(rawJSON) + "md5forencrypt"
	sum := md5.Sum([]byte(msg))
	digest := hex.EncodeToString(sum[:])
	plain := []byte(signPath + "-36cd479b6b5-" + string(rawJSON) + "-36cd479b6b5-" + digest)

	block, err := aes.NewCipher([]byte(neteaseEAPIKey))
	if err != nil {
		return "", err
	}
	bs := block.BlockSize()
	pad := bs - len(plain)%bs
	padded := make([]byte, len(plain)+pad)
	copy(padded, plain)
	for i := len(plain); i < len(padded); i++ {
		padded[i] = byte(pad)
	}
	out := make([]byte, len(padded))
	for off := 0; off < len(padded); off += bs {
		block.Encrypt(out[off:off+bs], padded[off:off+bs])
	}
	return strings.ToUpper(hex.EncodeToString(out)), nil
}

func eapiDecrypt(b []byte) ([]byte, error) {
	block, err := aes.NewCipher([]byte(neteaseEAPIKey))
	if err != nil {
		return nil, err
	}
	bs := block.BlockSize()
	if len(b) == 0 || len(b)%bs != 0 {
		return nil, errors.New("invalid ciphertext block length")
	}
	out := make([]byte, len(b))
	for off := 0; off < len(b); off += bs {
		block.Decrypt(out[off:off+bs], b[off:off+bs])
	}
	pad := int(out[len(out)-1])
	if pad == 0 || pad > bs || pad > len(out) {
		return nil, errors.New("invalid pkcs7 padding")
	}
	for i := len(out) - pad; i < len(out); i++ {
		if int(out[i]) != pad {
			return nil, errors.New("invalid pkcs7 padding")
		}
	}
	return out[:len(out)-pad], nil
}

func (p *lyricsProvider) neteasePost(ctx context.Context, endpoint string, bodyObj any) ([]byte, error) {
	signPath := "/api/" + strings.TrimPrefix(endpoint, "/")
	enc, err := eapiEncrypt(signPath, bodyObj)
	if err != nil {
		return nil, err
	}
	form := url.Values{"params": {enc}}
	target := strings.TrimRight(p.netease, "/") + "/eapi/" + strings.TrimPrefix(endpoint, "/")

	ctx, cancel := context.WithTimeout(ctx, lyricsProviderTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", neteaseUserAgent)
	req.Header.Set("Referer", neteaseReferer)
	req.Header.Set("Origin", neteaseOrigin)
	req.Header.Set("Cookie", neteaseCookie)

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &statusError{code: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "{") {
		return raw, nil
	}
	if dec, derr := eapiDecrypt(raw); derr == nil && utf8.Valid(dec) {
		return dec, nil
	}
	if hexBytes, herr := hex.DecodeString(trimmed); herr == nil {
		if dec, derr := eapiDecrypt(hexBytes); derr == nil && utf8.Valid(dec) {
			return dec, nil
		}
	}
	return nil, errors.New("netease response undecodable")
}

type neteaseArtist struct {
	Name string `json:"name"`
}

type neteaseHit struct {
	ID       int64           `json:"id"`
	Name     string          `json:"name"`
	Ar       []neteaseArtist `json:"ar"`
	Artists  []neteaseArtist `json:"artists"`
	Dt       int             `json:"dt"`
	Duration int             `json:"duration"`
}

func (h *neteaseHit) artistList() []neteaseArtist {
	if len(h.Ar) > 0 {
		return h.Ar
	}
	return h.Artists
}

func (h *neteaseHit) durationSec() float64 {
	ms := h.Dt
	if ms <= 0 {
		ms = h.Duration
	}
	if ms <= 0 {
		return 0
	}
	return float64(ms) / 1000.0
}

func neteaseBest(hits []neteaseHit, artist, title string, durationSec float64) *neteaseHit {
	wantTitle := strings.ToLower(strings.TrimSpace(title))
	wantArtist := strings.ToLower(strings.TrimSpace(artist))
	best, bestRank := -1, 0
	for i := range hits {
		h := &hits[i]
		if h.ID <= 0 || strings.ToLower(strings.TrimSpace(h.Name)) != wantTitle {
			continue
		}
		rank := 1
		arts := h.artistList()
		names := make([]string, 0, len(arts))
		artistHit := false
		for _, a := range arts {
			n := strings.TrimSpace(a.Name)
			if n != "" {
				names = append(names, n)
				if wantArtist != "" && strings.EqualFold(n, wantArtist) {
					artistHit = true
				}
			}
		}
		if strings.EqualFold(strings.Join(names, ","), wantArtist) || artistHit {
			rank++
		}
		if d := h.durationSec(); durationSec >= 1 && d >= 1 && math.Abs(d-durationSec) <= 2 {
			rank++
		}
		if rank > bestRank {
			best, bestRank = i, rank
		}
	}
	if best < 0 {
		return nil
	}
	return &hits[best]
}

func (p *lyricsProvider) fetchNetease(ctx context.Context, artist, title string, durationSec float64) (string, string, bool, bool, string, string) {
	reqHeader, _ := json.Marshal(map[string]any{
		"os":        "pc",
		"appver":    "3.0.18.203152",
		"requestId": strconv.FormatInt(time.Now().UnixMilli(), 10),
	})
	rawSearch, err := p.neteasePost(ctx, "cloudsearch/pc", map[string]any{
		"s":      strings.TrimSpace(title + " " + artist),
		"type":   1,
		"limit":  10,
		"offset": 0,
		"total":  true,
		"header": string(reqHeader),
	})
	if err != nil {
		p.log.Debug("netease search failed", "err", err, "artist", artist, "title", title)
		return "", "", false, false, "", "search failed (" + err.Error() + ")"
	}
	var sr struct {
		Code   int `json:"code"`
		Result struct {
			Songs []neteaseHit `json:"songs"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawSearch, &sr); err != nil {
		return "", "", false, false, "", "search response undecodable"
	}
	if sr.Code != 0 && sr.Code != 200 {
		return "", "", false, false, "", "search code " + strconv.Itoa(sr.Code)
	}
	h := neteaseBest(sr.Result.Songs, artist, title, durationSec)
	if h == nil {
		p.log.Debug("netease search: no title match", "artist", artist, "title", title)
		return "", "", false, false, "", "no title match in search"
	}

	rawLyric, err := p.neteasePost(ctx, "song/lyric/v1", map[string]any{
		"id":     h.ID,
		"cp":     false,
		"tv":     -1,
		"lv":     -1,
		"rv":     -1,
		"kv":     -1,
		"yv":     -1,
		"ytv":    -1,
		"yrv":    -1,
		"header": string(reqHeader),
	})
	if err != nil {
		p.log.Debug("netease lyrics failed", "err", err, "id", h.ID)
		return "", "", false, false, "", "lyrics fetch failed (" + err.Error() + ")"
	}
	var lr struct {
		Code      int  `json:"code"`
		PureMusic bool `json:"pureMusic"`
		LRC       struct {
			Lyric string `json:"lyric"`
		} `json:"lrc"`
		YRC struct {
			Lyric string `json:"lyric"`
		} `json:"yrc"`
	}
	if err := json.Unmarshal(rawLyric, &lr); err != nil {
		return "", "", false, false, "", "lyrics response undecodable"
	}
	if lr.Code != 0 && lr.Code != 200 {
		return "", "", false, false, "", "lyrics code " + strconv.Itoa(lr.Code)
	}

	var lrc, file string
	if strings.TrimSpace(lr.YRC.Lyric) != "" {
		lrc, file = neteaseToLRC(lr.YRC.Lyric, h.Name, artist)
	}
	if lrc == "" && strings.TrimSpace(lr.LRC.Lyric) != "" {
		lrc, _ = neteaseToLRC(lr.LRC.Lyric, h.Name, artist)
		file = ""
	}
	if lrc == "" {
		if lr.PureMusic {
			return "", "", false, true, "", "matched '" + h.Name + "' (instrumental)"
		}
		return "", "", false, false, "", "matched '" + h.Name + "' but no usable lyrics"
	}
	link := "https://music.163.com/#/song?id=" + strconv.FormatInt(h.ID, 10)
	return lrc, file, hasLRC(lrc), lr.PureMusic, link, "matched '" + h.Name + "' on Netease Cloud Music"
}

type neteaseLRCLine struct {
	Start int
	End   int
	Value string
	Words []wordCue
}

func neteaseToLRC(raw, songTitle, artist string) (string, string) {
	type parsedRow struct {
		neteaseLRCLine
		timed bool
	}
	var rows []parsedRow
	var metas []string
	anyTimed := false

	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\uFEFF"))
		if line == "" {
			continue
		}
		if isNeteaseJSONLine(line) {
			continue
		}
		if m := yrcLineStamp.FindStringSubmatch(line); m != nil {
			start, _ := strconv.Atoi(m[1])
			dur, _ := strconv.Atoi(m[2])
			val, words := yrcWords(m[3])
			val = strings.TrimSpace(val)
			if val == "" {
				continue
			}
			anyTimed = true
			rows = append(rows, parsedRow{
				neteaseLRCLine: neteaseLRCLine{Start: start, End: start + dur, Value: val, Words: words},
				timed:          true,
			})
			continue
		}
		if strings.HasPrefix(line, "[") {
			pos := 0
			var stamps []int
			var metaLine string
			for pos < len(line) && line[pos] == '[' {
				end := strings.IndexByte(line[pos:], ']')
				if end < 0 {
					break
				}
				tok := line[pos+1 : pos+end]
				pos = pos + end + 1
				if ms, ok := parseStamp(tok); ok {
					stamps = append(stamps, ms)
					continue
				}
				if key, val := splitTag(tok); key != "" {
					switch key {
					case "ti", "ar", "la", "lang", "offset":
						metaLine = "[" + key + ":" + val + "]"
					}
				}
			}
			if len(stamps) > 0 {
				rest := strings.TrimSpace(lrcWordMarker.ReplaceAllString(line[pos:], ""))
				if rest != "" {
					anyTimed = true
					for _, ms := range stamps {
						rows = append(rows, parsedRow{
							neteaseLRCLine: neteaseLRCLine{Start: ms, Value: rest},
							timed:          true,
						})
					}
				}
				continue
			}
			if metaLine != "" {
				metas = append(metas, metaLine)
				continue
			}
		}
		rows = append(rows, parsedRow{neteaseLRCLine: neteaseLRCLine{Value: line}})
	}

	filtered := make([]neteaseLRCLine, 0, len(rows))
	leading := true
	for _, r := range rows {
		if anyTimed && !r.timed {
			continue
		}
		val := strings.TrimSpace(r.Value)
		if val == "" || isPureMusicNotice(val) {
			continue
		}
		if leading && isNeteaseTopTrash(val, songTitle, artist, r.Start) {
			continue
		}
		leading = false
		filtered = append(filtered, r.neteaseLRCLine)
	}
	if len(filtered) == 0 {
		return "", ""
	}
	if anyTimed {
		sort.SliceStable(filtered, func(i, j int) bool {
			return filtered[i].Start < filtered[j].Start
		})
	}

	var lrc strings.Builder
	for _, m := range metas {
		lrc.WriteString(m)
		lrc.WriteByte('\n')
	}
	for _, l := range filtered {
		if anyTimed {
			fmt.Fprintf(&lrc, "[%02d:%02d.%02d] %s\n", l.Start/60000, (l.Start%60000)/1000, (l.Start%1000)/10, l.Value)
		} else {
			lrc.WriteString(l.Value)
			lrc.WriteByte('\n')
		}
	}

	hasWords := false
	for _, l := range filtered {
		if len(l.Words) > 0 {
			hasWords = true
			break
		}
	}
	if !hasWords {
		return lrc.String(), ""
	}

	var yml strings.Builder
	fmt.Fprintf(&yml, "metadata:\n  language: %s\nlines:\n", neteaseLang(filtered))
	for _, l := range filtered {
		fmt.Fprintf(&yml, "  - text: %q\n    start_ms: %d\n    end_ms: %d\n", l.Value, l.Start, l.End)
		if len(l.Words) > 0 {
			yml.WriteString("    words:\n")
			for _, w := range l.Words {
				fmt.Fprintf(&yml, "      - text: %q\n        start_ms: %d\n", w.Value, w.Start)
			}
		}
	}
	return lrc.String(), yml.String()
}

func isNeteaseJSONLine(line string) bool {
	if !strings.HasPrefix(line, "{") || !strings.HasSuffix(line, "}") {
		return false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		return false
	}
	_, hasC := obj["c"]
	_, hasT := obj["t"]
	_, hasTx := obj["tx"]
	return hasC || (hasT && hasTx)
}

func isPureMusicNotice(val string) bool {
	switch strings.TrimSpace(val) {
	case "纯音乐，请欣赏", "纯音乐,请欣赏", "该歌曲为没有填词的纯音乐，请您欣赏",
		"此歌曲为没有填词的纯音乐，请您欣赏", "本歌曲为没有填词的纯音乐", "纯音乐", "暂无歌词":
		return true
	}
	return false
}

func isNeteaseTopTrash(val, songTitle, artist string, startMs int) bool {
	if neteaseCreditPrefix.MatchString(val) {
		return true
	}
	if startMs <= 5000 && songTitle != "" && artist != "" {
		if strings.EqualFold(val, songTitle+" - "+artist) ||
			strings.EqualFold(val, artist+" - "+songTitle) ||
			strings.EqualFold(val, songTitle+"-"+artist) ||
			strings.EqualFold(val, artist+"-"+songTitle) {
			return true
		}
	}
	return false
}

func yrcWords(body string) (string, []wordCue) {
	matches := yrcWordMarker.FindAllStringSubmatchIndex(body, -1)
	if len(matches) == 0 {
		return strings.TrimSpace(body), nil
	}
	var text strings.Builder
	var words []wordCue
	for i, m := range matches {
		s, _ := strconv.Atoi(body[m[2]:m[3]])
		endIdx := len(body)
		if i+1 < len(matches) {
			endIdx = matches[i+1][0]
		}
		tok := body[m[1]:endIdx]
		if tok == "" {
			continue
		}
		words = append(words, wordCue{Start: s, Value: tok})
		text.WriteString(tok)
	}
	return text.String(), words
}

func neteaseLang(lines []neteaseLRCLine) string {
	for _, l := range lines {
		for _, r := range l.Value {
			if (r >= 0x4e00 && r <= 0x9fff) || (r >= 0x3040 && r <= 0x30ff) || (r >= 0xac00 && r <= 0xd7af) {
				return "zh"
			}
		}
	}
	return "en"
}
