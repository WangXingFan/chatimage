package sentinel

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/rand"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	SDKVersion = "20260810913b"
	SDKURL     = "https://sentinel.openai.com/sentinel/" + SDKVersion + "/sdk.js"
)

var docProbeKeys = []string{
	"head", "body", "scripts", "URL", "documentURI", "referrer", "title",
	"cookie", "readyState", "characterSet", "contentType", "location", "hidden",
}

var winProbeKeys = []string{
	"setTimeout", "clearTimeout", "fetch", "location", "history", "navigator",
	"document", "screen", "localStorage", "sessionStorage", "performance",
	"cancelIdleCallback", "requestIdleCallback", "matchMedia", "indexedDB",
}

// BrowserConfig 是 requirements token 携带的浏览器画像，需要与真实请求头保持一致。
type BrowserConfig struct {
	UserAgent           string
	Language            string
	Languages           string
	ScreenWidth         int
	ScreenHeight        int
	HardwareConcurrency int
}

var DefaultBrowserConfig = BrowserConfig{
	UserAgent:           "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36",
	Language:            "en-US",
	Languages:           "en-US,en",
	ScreenWidth:         1920,
	ScreenHeight:        1080,
	HardwareConcurrency: 8,
}

func (c BrowserConfig) fields() []any {
	now := time.Now()
	timeOrigin := now.UnixMilli() - int64(8+rand.Intn(33))
	perfNow := now.UnixMilli() - timeOrigin
	return []any{
		c.ScreenWidth + c.ScreenHeight,
		now.Format("Mon Jan 02 2006 15:04:05 GMT-0700 (MST)"),
		int64(4294705152),
		int64(0),
		c.UserAgent,
		SDKURL,
		"",
		c.Language,
		c.Languages,
		int64(0),
		"undefined",
		docProbeKeys[rand.Intn(len(docProbeKeys))],
		winProbeKeys[rand.Intn(len(winProbeKeys))],
		perfNow,
		uuid.NewString(),
		"",
		c.HardwareConcurrency,
		timeOrigin,
		int64(0), int64(0), int64(0), int64(0), int64(0), int64(0), int64(0),
	}
}

// RequirementsToken 生成 /sentinel/req 请求体里的 p（gAAAAAC...~S）。
func (c BrowserConfig) RequirementsToken() (string, error) {
	payload, err := solvePow(c.fields(), uuid.NewString(), "0")
	if err != nil {
		return "", err
	}
	return "gAAAAAC" + payload + "~S", nil
}

// ProofToken 按服务端下发的 seed / difficulty 求解 PoW，产出 gAAAAAB...~S。
func (c BrowserConfig) ProofToken(seed, difficulty string) (string, error) {
	difficulty = strings.TrimSpace(difficulty)
	if difficulty == "" {
		difficulty = "0"
	}
	payload, err := solvePow(c.fields(), seed, difficulty)
	if err != nil {
		return "", err
	}
	return "gAAAAAB" + payload + "~S", nil
}

func solvePow(config []any, seed, difficulty string) (string, error) {
	started := time.Now()
	for attempt := 0; attempt < 500000; attempt++ {
		config[3] = int64(attempt)
		config[9] = time.Since(started).Milliseconds()
		data, err := json.Marshal(config)
		if err != nil {
			return "", err
		}
		payload := base64.StdEncoding.EncodeToString(data)
		hash := sentinelFNV1A32(seed + payload)
		prefixLength := min(len(difficulty), len(hash))
		if hash[:prefixLength] <= difficulty {
			return payload, nil
		}
	}
	return "", errors.New("Sentinel PoW 求解超时")
}

func sentinelFNV1A32(text string) string {
	hash := uint32(2166136261)
	for _, char := range text {
		hash ^= uint32(char)
		hash *= 16777619
	}
	hash ^= hash >> 16
	hash *= 2246822507
	hash ^= hash >> 13
	hash *= 3266489909
	hash ^= hash >> 16
	return strings.ToLower(leftPadHex(hash))
}

func leftPadHex(value uint32) string {
	const digits = "0123456789abcdef"
	buf := make([]byte, 8)
	for i := 7; i >= 0; i-- {
		buf[i] = digits[value&0xf]
		value >>= 4
	}
	return string(buf)
}

// BuildTokenHeader 构造 openai-sentinel-token 请求头值。
func BuildTokenHeader(p, t, challenge, deviceID, flow string) (string, error) {
	data, err := json.Marshal(struct {
		P    string `json:"p"`
		T    string `json:"t"`
		C    string `json:"c"`
		ID   string `json:"id"`
		Flow string `json:"flow"`
	}{p, t, challenge, deviceID, flow})
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// BuildSOHeader 构造 openai-sentinel-so-token 请求头值。
func BuildSOHeader(so, challenge, deviceID, flow string) (string, error) {
	data, err := json.Marshal(struct {
		SO   string `json:"so"`
		C    string `json:"c"`
		ID   string `json:"id"`
		Flow string `json:"flow"`
	}{so, challenge, deviceID, flow})
	if err != nil {
		return "", err
	}
	return string(data), nil
}
