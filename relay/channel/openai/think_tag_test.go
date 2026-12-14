package openai

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func thinkTagRelayInfo(t *testing.T, c *gin.Context, stream bool, enabled bool) *relaycommon.RelayInfo {
	t.Helper()
	info, err := relaycommon.GenRelayInfo(c, types.RelayFormatOpenAI, &dto.GeneralOpenAIRequest{Model: "deepseek-r1", Stream: &stream}, nil)
	require.NoError(t, err)
	info.ChannelMeta = &relaycommon.ChannelMeta{
		UpstreamModelName: "DeepSeek-R1",
		ChannelSetting:    dto.ChannelSettings{ThinkTagToReasoning: enabled},
	}
	info.DisablePing = true
	return info
}

func TestOaiStreamHandlerThinkTagToReasoning(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	content := func(text string) string {
		return `{"id":"c1","object":"chat.completion.chunk","model":"DeepSeek-R1","choices":[{"index":0,"delta":{"content":` + common.GetJsonString(text) + `}}],"provider_specific_fields":{"source":"litellm"}}`
	}
	finish := func(reason string) string {
		return `{"id":"c1","object":"chat.completion.chunk","model":"DeepSeek-R1","choices":[{"index":0,"delta":{},"finish_reason":"` + reason + `"}],"usage":{"prompt_tokens":9,"completion_tokens":20,"total_tokens":29}}`
	}
	opening := `{"id":"c1","object":"chat.completion.chunk","model":"DeepSeek-R1","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`

	tests := []struct {
		name          string
		events        []string
		wantReasoning string
		wantContent   string
	}{
		{
			name:          "a reply with only the closing tag splits at it",
			events:        []string{opening, content("First"), content(" step\n"), content("</think>"), content("\n\n"), content("Answer"), finish("stop")},
			wantReasoning: "First step",
			wantContent:   "Answer",
		},
		{
			name:          "an opening tag and a closing tag split across chunks are both removed",
			events:        []string{opening, content("<think>\n"), content("Why"), content(" so</th"), content("ink>\n\nOK"), finish("stop")},
			wantReasoning: "Why so",
			wantContent:   "OK",
		},
		{
			name: "an upstream that sends reasoning_content passes through",
			events: []string{
				opening,
				`{"id":"c1","object":"chat.completion.chunk","model":"DeepSeek-R1","choices":[{"index":0,"delta":{"reasoning_content":"Think"}}]}`,
				content("Use </think> tags"),
				finish("stop"),
			},
			wantReasoning: "Think",
			wantContent:   "Use </think> tags",
		},
		{
			name:          "a reply cut before the closing tag is all reasoning",
			events:        []string{opening, content("Still"), content(" thinking"), finish("length")},
			wantReasoning: "Still thinking",
			wantContent:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var upstream strings.Builder
			for _, event := range tt.events {
				upstream.WriteString("data: " + event + "\n\n")
			}
			upstream.WriteString("data: [DONE]\n\n")

			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			info := thinkTagRelayInfo(t, c, true, true)

			usage, apiErr := OaiStreamHandler(c, info, &http.Response{Body: io.NopCloser(strings.NewReader(upstream.String()))})
			require.Nil(t, apiErr)
			require.NotNil(t, usage)
			assert.Equal(t, 20, usage.CompletionTokens)

			var reasoning, answer strings.Builder
			for line := range strings.SplitSeq(recorder.Body.String(), "\n") {
				payload, ok := strings.CutPrefix(line, "data: ")
				if !ok || payload == "[DONE]" {
					continue
				}
				var chunk dto.ChatCompletionsStreamResponse
				require.NoError(t, common.UnmarshalJsonStr(payload, &chunk))
				for _, choice := range chunk.Choices {
					reasoning.WriteString(choice.Delta.GetReasoningContent())
					answer.WriteString(choice.Delta.GetContentString())
				}
			}
			assert.Equal(t, tt.wantReasoning, reasoning.String())
			assert.Equal(t, tt.wantContent, answer.String())
			assert.NotContains(t, recorder.Body.String(), `"content":"</think>"`)
		})
	}
}

func TestOpenaiHandlerThinkTagToReasoning(t *testing.T) {
	tests := []struct {
		name          string
		enabled       bool
		message       string
		wantReasoning string
		wantContent   string
	}{
		{
			name:          "the closing tag splits reasoning from the answer",
			enabled:       true,
			message:       `{"role":"assistant","content":"Step one\n</think>\n\nAnswer"}`,
			wantReasoning: "Step one",
			wantContent:   "Answer",
		},
		{
			name:          "a reply that never closes the tag is all reasoning",
			enabled:       true,
			message:       `{"role":"assistant","content":"<think>\nOnly thinking"}`,
			wantReasoning: "Only thinking",
			wantContent:   "",
		},
		{
			name:          "an upstream reasoning_content passes through",
			enabled:       true,
			message:       `{"role":"assistant","reasoning_content":"Think","content":"Use </think> tags"}`,
			wantReasoning: "Think",
			wantContent:   "Use </think> tags",
		},
		{
			name:          "the switch off leaves the content as sent",
			enabled:       false,
			message:       `{"role":"assistant","content":"Step one\n</think>\n\nAnswer"}`,
			wantReasoning: "",
			wantContent:   "Step one\n</think>\n\nAnswer",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"id":"c1","object":"chat.completion","model":"DeepSeek-R1","choices":[{"index":0,"message":` + tt.message +
				`,"finish_reason":"stop","provider_specific_fields":{"stop_reason":null}}],"usage":{"prompt_tokens":9,"completion_tokens":20,"total_tokens":29}}`

			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			info := thinkTagRelayInfo(t, c, false, tt.enabled)

			_, apiErr := OpenaiHandler(c, info, &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))})
			require.Nil(t, apiErr)

			var out dto.OpenAITextResponse
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &out))
			require.Len(t, out.Choices, 1)
			assert.Equal(t, tt.wantReasoning, out.Choices[0].Message.GetReasoningContent())
			assert.Equal(t, tt.wantContent, out.Choices[0].Message.StringContent())
			assert.Contains(t, recorder.Body.String(), `"provider_specific_fields"`)
		})
	}
}
