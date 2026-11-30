package preflight

import (
	"fmt"
	"strings"
	"testing"
)

// FuzzImageEstimate checks the input token estimate of a body with base64
// images (ADR 0038). The bytes of an image do not count as text: each
// image adds at most MaxImageTokens to the estimate of the other bytes. A
// base64 PDF is not an image, so all its bytes count. Before 0e8a7d5, the
// estimate counted the base64 data of images as text, so a request with a
// screenshot reserved hundreds of thousands of tokens.
func FuzzImageEstimate(f *testing.F) {
	// The bug: one screenshot of 1 MB as base64 counted as 250,000 tokens.
	f.Add(uint8(0), 1_000_000, 200, uint8(1))
	f.Add(uint8(1), 300_000, 50, uint8(2))
	f.Add(uint8(2), 400_000, 10, uint8(1))
	f.Add(uint8(3), 8, 0, uint8(3))
	f.Add(uint8(0), 0, 4000, uint8(0))
	f.Fuzz(func(t *testing.T, format uint8, dataLen, textLen int, images uint8) {
		dataLen = min(max(dataLen, 0), 2_000_000)
		textLen = min(max(textLen, 0), 100_000)
		n := int(images % 4)
		data := strings.Repeat("iVBORw0KGgo", dataLen/11+1)[:dataLen]
		var blocks []string
		for range n {
			switch format % 4 {
			case 0: // A Messages API image.
				blocks = append(blocks, fmt.Sprintf(`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"%s"}}`, data))
			case 1: // A Chat Completions image URL.
				blocks = append(blocks, fmt.Sprintf(`{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,%s"}}`, data))
			case 2: // A Responses API image.
				blocks = append(blocks, fmt.Sprintf(`{"type":"input_image","image_url":"data:image/webp;base64,%s"}`, data))
			case 3: // A Messages API PDF: not an image.
				blocks = append(blocks, fmt.Sprintf(`{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"%s"}}`, data))
			}
		}
		blocks = append(blocks, fmt.Sprintf(`{"type":"text","text":"%s"}`, strings.Repeat("a", textLen)))
		body := `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":[` + strings.Join(blocks, ",") + `]}]}`
		if format%4 == 2 {
			body = `{"model":"m","input":[{"role":"user","content":[` + strings.Join(blocks, ",") + `]}]}`
		}
		r, err := Decode([]byte(body))
		if err != nil {
			t.Fatalf("Decode: %v", err)
		}
		got := r.EstimateInputTokens(len(body))
		// imageBytes is the body bytes of the image values: the data of
		// each image, with its quotes and its data URL prefix.
		value := `"` + data + `"`
		switch format % 4 {
		case 1:
			value = `"data:image/jpeg;base64,` + data + `"`
		case 2:
			value = `"data:image/webp;base64,` + data + `"`
		}
		imageBytes := n * len(value)
		textTokens := EstimateInputTokens(len(body) - imageBytes)
		asText := EstimateInputTokens(len(body))
		switch {
		case format%4 == 3:
			if got != asText {
				t.Fatalf("%d PDFs of %d bytes: estimate %d, want %d: a PDF counts as text", n, dataLen, got, asText)
			}
		case got > textTokens+int64(n)*MaxImageTokens+1:
			t.Fatalf("%d images of %d bytes and %d bytes of text: estimate %d tokens, want at most %d", n, dataLen, textLen, got, textTokens+int64(n)*MaxImageTokens+1)
		case got > asText+int64(n):
			t.Fatalf("%d images of %d bytes: estimate %d, more than the %d of the bytes as text", n, dataLen, got, asText)
		case got < textTokens:
			t.Fatalf("%d images of %d bytes and %d bytes of text: estimate %d, less than the %d of the text", n, dataLen, textLen, got, textTokens)
		}
	})
}
