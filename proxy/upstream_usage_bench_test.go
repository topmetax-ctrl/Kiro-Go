package proxy

import (
	"fmt"
	"strings"
	"testing"
)

// benchStream builds a realistic relayed stream: a message_start with usage,
// many small text deltas, then the terminal frames. It is what the usage
// scanner sees for an ordinary Claude turn.
func benchAnthropicStream(deltas int) []byte {
	var b strings.Builder
	b.WriteString("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-opus-5-5\",\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"usage\":{\"input_tokens\":4,\"cache_creation_input_tokens\":7861,\"cache_read_input_tokens\":346701,\"output_tokens\":0}}}\n\n")
	b.WriteString("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
	for i := 0; i < deltas; i++ {
		fmt.Fprintf(&b, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"token %d of the answer \"}}\n\n", i)
	}
	b.WriteString("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
	b.WriteString("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":812}}\n\n")
	b.WriteString("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	return []byte(b.String())
}

func benchOpenAIStream(deltas int) []byte {
	var b strings.Builder
	for i := 0; i < deltas; i++ {
		fmt.Fprintf(&b, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"token %d \"},\"finish_reason\":null}]}\n\n", i)
	}
	b.WriteString("data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1200,\"completion_tokens\":400,\"total_tokens\":1600}}\n\n")
	b.WriteString("data: [DONE]\n\n")
	return []byte(b.String())
}

// benchScan feeds the stream in 4 KiB writes, like the relay copy loop.
func benchScan(b *testing.B, stream []byte) {
	b.ReportAllocs()
	b.SetBytes(int64(len(stream)))
	for i := 0; i < b.N; i++ {
		s := &usageScanner{}
		for off := 0; off < len(stream); off += 4096 {
			end := off + 4096
			if end > len(stream) {
				end = len(stream)
			}
			_, _ = s.Write(stream[off:end])
		}
		_ = s.Counts()
		_ = s.Terminal()
	}
}

func BenchmarkUsageScannerAnthropic(b *testing.B) { benchScan(b, benchAnthropicStream(800)) }
func BenchmarkUsageScannerOpenAI(b *testing.B)    { benchScan(b, benchOpenAIStream(800)) }
