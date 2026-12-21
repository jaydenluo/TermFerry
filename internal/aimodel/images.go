package aimodel

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"strings"
)

type AgentImage struct {
	mediaType string
	data      string
}

var errImage = errors.New("图片无效或过大，请重新选择图片")
var errImageRequest = errors.New("模型拒绝了带图片的请求，请检查模型是否支持识图，或减少图片后重试")

// Only accept inline raster images. Never fetch a URL supplied by a client.
func ParseAgentImages(urls []string) ([]AgentImage, error) {
	if len(urls) > 4 {
		return nil, errImage
	}
	var images []AgentImage
	remaining := 4 << 20
	for _, url := range urls {
		header, data, ok := strings.Cut(url, ",")
		if !ok || (header != "data:image/jpeg;base64" && header != "data:image/png;base64") ||
			len(data) > base64.StdEncoding.EncodedLen(remaining) || strings.ContainsAny(data, "\r\n") {
			return nil, errImage
		}
		raw, err := base64.StdEncoding.Strict().DecodeString(data)
		if err != nil || len(raw) > remaining {
			return nil, errImage
		}
		remaining -= len(raw)
		cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil || header != "data:image/"+format+";base64" || cfg.Width > 2048 || cfg.Height > 2048 {
			return nil, errImage
		}
		if _, _, err = image.Decode(bytes.NewReader(raw)); err != nil {
			return nil, errImage
		}
		images = append(images, AgentImage{"image/" + format, data})
	}
	return images, nil
}

func agentUserMessage(provider, prompt string, images []AgentImage) object {
	message := object{"role": "user", "content": prompt}
	if len(images) == 0 {
		return message
	}
	if provider == "ollama" {
		payload := make([]string, len(images))
		for i, img := range images {
			payload[i] = img.data
		}
		message["images"] = payload
		return message
	}
	content := []object{{"type": "text", "text": prompt}}
	for _, img := range images {
		if provider == "anthropic" {
			content = append(content, object{"type": "image", "source": object{
				"type": "base64", "media_type": img.mediaType, "data": img.data,
			}})
		} else {
			content = append(content, object{"type": "image_url", "image_url": object{
				"url": "data:" + img.mediaType + ";base64," + img.data,
			}})
		}
	}
	message["content"] = content
	return message
}
