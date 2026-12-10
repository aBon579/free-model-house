package creditlane

import (
	"context"
	"strings"
	"testing"

	"github.com/aBon579/free-model-house/internal/credit"
	"github.com/aBon579/free-model-house/internal/lane"
)

// MiniMax Code 说的是 **Anthropic Messages** 协议 —— 这一档不走翻译，
// 直接交给内置的 messages 解码器。下面的用例盯住"翻译"这条路一旦被误用
// 就会露馅的地方：块序号、思考、工具参数、用量、结束原因。

func minimaxAnthropicStream() string {
	return strings.Join([]string{
		`data: {"type":"message_start","message":{"usage":{"input_tokens":11,"output_tokens":1}}}`,
		"",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		"",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"先想一下"}}`,
		"",
		`data: {"type":"content_block_stop","index":0}`,
		"",
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		"",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"你好"}}`,
		"",
		`data: {"type":"content_block_stop","index":1}`,
		"",
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
		"",
		`data: {"type":"message_stop"}`,
		"",
	}, "\n")
}

func TestMinimaxAnthropicStreamIsDecoded(t *testing.T) {
	url := sseURL(t, minimaxAnthropicStream())
	l, _ := laneFor(url, credit.WireMinimax, account("a1", "minimax", "MiniMax-M3"))
	var s seen
	usage, finish, uerr := l.Do(context.Background(), turnFor("minimax/MiniMax-M3"), s.emit)
	if uerr != nil {
		t.Fatalf("unexpected error: %v", uerr)
	}
	if s.text != "你好" {
		t.Fatalf("text = %q", s.text)
	}
	if s.reason != "先想一下" {
		t.Fatalf("thinking = %q", s.reason)
	}
	if usage == nil || usage.Input != 11 || usage.Output != 5 {
		t.Fatalf("usage = %#v", usage)
	}
	if finish != lane.FinishStop {
		t.Fatalf("finish = %v", finish)
	}
}

// 工具调用：content_block_start 宣告名字，input_json_delta 拼参数。
func TestMinimaxAnthropicToolCall(t *testing.T) {
	body := strings.Join([]string{
		`data: {"type":"message_start","message":{"usage":{"input_tokens":5,"output_tokens":1}}}`,
		"",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"weather","input":{}}}`,
		"",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`,
		"",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"上海\"}"}}`,
		"",
		`data: {"type":"content_block_stop","index":0}`,
		"",
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}`,
		"",
		`data: {"type":"message_stop"}`,
		"",
	}, "\n")
	url := sseURL(t, body)
	l, _ := laneFor(url, credit.WireMinimax, account("a1", "minimax", "MiniMax-M3"))
	var s seen
	_, finish, uerr := l.Do(context.Background(), turnFor("minimax/MiniMax-M3"), s.emit)
	if uerr != nil {
		t.Fatalf("unexpected error: %v", uerr)
	}
	if s.toolName != "weather" || s.toolID != "toolu_1" {
		t.Fatalf("tool block not announced: name=%q id=%q", s.toolName, s.toolID)
	}
	if s.args != `{"city":"上海"}` {
		t.Fatalf("tool arguments = %q", s.args)
	}
	if finish != lane.FinishToolCalls {
		t.Fatalf("finish = %v, want tool calls", finish)
	}
}

// ⚠️ 流里的错误信封要能变成车道错误，而不是"内容全空但流正常结束"。
func TestMinimaxAnthropicStreamError(t *testing.T) {
	body := strings.Join([]string{
		`data: {"type":"message_start","message":{"usage":{"input_tokens":1,"output_tokens":0}}}`,
		"",
		`data: {"type":"error","error":{"type":"invalid_request_error","message":"model not found"}}`,
		"",
	}, "\n")
	url := sseURL(t, body)
	l, _ := laneFor(url, credit.WireMinimax, account("a1", "minimax", "MiniMax-M3"))
	var s seen
	_, _, uerr := l.Do(context.Background(), turnFor("minimax/MiniMax-M3"), s.emit)
	if uerr == nil {
		t.Fatal("an in-stream error must not be swallowed")
	}
	if !strings.Contains(uerr.Message, "model not found") {
		t.Fatalf("message lost: %v", uerr)
	}
}

// 模型 id 要带提供方段，车道才知道往哪条上游走。
func TestMinimaxModelIDShape(t *testing.T) {
	if got := FormatModelID("minimax", "MiniMax-M3"); got != "credit/minimax/MiniMax-M3" {
		t.Fatalf("model id = %q", got)
	}
}
