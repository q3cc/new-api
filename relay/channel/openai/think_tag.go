package openai

import (
	"fmt"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/relaykit/dto"
)

const (
	thinkOpenTag  = "<think>"
	thinkCloseTag = "</think>"
)

// thinkTagPhase is where a choice stands in a reply whose reasoning arrives
// in content.
type thinkTagPhase int

const (
	thinkTagUndecided thinkTagPhase = iota // no text yet
	thinkTagReasoning                      // before </think>
	thinkTagAnswer                         // after </think>
	thinkTagUpstream                       // the upstream separates the reasoning itself
)

// thinkTagChoice splits one choice's content for think_tag_to_reasoning.
// Like the DeepSeek-R1 reasoning parser of vLLM, it takes everything before
// </think> for reasoning even without an opening <think>, because the R1
// chat template opens that tag in the prompt; a reply that never closes it
// is all reasoning.
type thinkTagChoice struct {
	phase thinkTagPhase
	// held is text kept back because it may still turn out to be part of a
	// tag split across chunks, or the newlines around one.
	held             string
	reasoningStarted bool
	answerStarted    bool
}

// split takes the next piece of content and returns the reasoning and the
// answer it holds. finished flushes the text kept back.
func (t *thinkTagChoice) split(text string, finished bool) (reasoning string, answer string) {
	text = t.held + text
	t.held = ""
	if t.phase == thinkTagUndecided {
		trimmed := strings.TrimLeft(text, " \t\r\n")
		partialOpenTag := len(trimmed) < len(thinkOpenTag) && strings.HasPrefix(thinkOpenTag, trimmed)
		if !finished && (trimmed == "" || partialOpenTag) {
			t.held = text
			return "", ""
		}
		if trimmed == "" {
			return "", text
		}
		t.phase = thinkTagReasoning
		text = strings.TrimPrefix(trimmed, thinkOpenTag)
	}
	if t.phase == thinkTagReasoning {
		end := strings.Index(text, thinkCloseTag)
		if end < 0 {
			if finished {
				return t.reasoningText(strings.TrimRight(text, "\r\n")), ""
			}
			keep := thinkTagTail(text)
			t.held = text[len(text)-keep:]
			return t.reasoningText(text[:len(text)-keep]), ""
		}
		reasoning = t.reasoningText(strings.TrimRight(text[:end], "\r\n"))
		text = text[end+len(thinkCloseTag):]
		t.phase = thinkTagAnswer
	}
	if !t.answerStarted {
		text = strings.TrimLeft(text, "\r\n")
		t.answerStarted = text != ""
	}
	return reasoning, text
}

// reasoningText drops the newlines that open the reasoning.
func (t *thinkTagChoice) reasoningText(text string) string {
	if !t.reasoningStarted {
		text = strings.TrimLeft(text, "\r\n")
		t.reasoningStarted = text != ""
	}
	return text
}

// thinkTagTail is the length of the end of text that may still precede
// </think>: the start of the tag and the newlines before it.
func thinkTagTail(text string) int {
	keep := 0
	for n := min(len(text), len(thinkCloseTag)-1); n > 0; n-- {
		if strings.HasSuffix(text, thinkCloseTag[:n]) {
			keep = n
			break
		}
	}
	return len(text) - len(strings.TrimRight(text[:len(text)-keep], "\r\n"))
}

// thinkTagStream applies think_tag_to_reasoning to a chat completion stream.
type thinkTagStream struct {
	choices map[int]*thinkTagChoice
}

func newThinkTagStream() *thinkTagStream {
	return &thinkTagStream{choices: make(map[int]*thinkTagChoice)}
}

// rewrite returns the stream event data with each choice's content split
// into reasoning_content and content; chunk is data already parsed. Every
// other field of the event is kept as the upstream sent it.
func (s *thinkTagStream) rewrite(data string, chunk *dto.ChatCompletionsStreamResponse) (string, error) {
	for pos, choice := range chunk.Choices {
		state := s.choices[choice.Index]
		if state == nil {
			state = &thinkTagChoice{}
			s.choices[choice.Index] = state
		}
		if state.phase == thinkTagUpstream {
			continue
		}
		content := choice.Delta.GetContentString()
		upstreamReasoning := choice.Delta.GetReasoningContent()
		contentPath := fmt.Sprintf("choices.%d.delta.content", pos)
		if state.phase == thinkTagUndecided && upstreamReasoning != "" {
			// The upstream separates the reasoning: pass the choice through,
			// returning any blank text kept back while undecided.
			state.phase = thinkTagUpstream
			if state.held == "" {
				continue
			}
			var err error
			if data, err = ojson.Set(data, contentPath, state.held+content); err != nil {
				return "", err
			}
			state.held = ""
			continue
		}

		finished := choice.FinishReason != nil && *choice.FinishReason != ""
		reasoning, answer := state.split(content, finished)
		if reasoning == "" && answer == content {
			continue
		}
		var err error
		if data, err = ojson.Set(data, contentPath, answer); err != nil {
			return "", err
		}
		if reasoning == "" {
			continue
		}
		reasoningPath := fmt.Sprintf("choices.%d.delta.reasoning_content", pos)
		if data, err = ojson.Set(data, reasoningPath, upstreamReasoning+reasoning); err != nil {
			return "", err
		}
	}
	return data, nil
}

// moveThinkTagReasoning applies think_tag_to_reasoning to a chat completion:
// it updates resp and returns body with the same change, keeping every
// other field of body as the upstream sent it.
func moveThinkTagReasoning(body []byte, resp *dto.OpenAITextResponse) ([]byte, error) {
	for pos := range resp.Choices {
		message := &resp.Choices[pos].Message
		content, ok := message.Content.(string)
		if !ok || content == "" || message.GetReasoningContent() != "" {
			continue
		}
		var state thinkTagChoice
		reasoning, answer := state.split(content, true)
		if reasoning == "" && answer == content {
			continue
		}
		message.SetStringContent(answer)
		var err error
		if body, err = ojson.SetBytes(body, fmt.Sprintf("choices.%d.message.content", pos), answer); err != nil {
			return nil, err
		}
		if reasoning == "" {
			continue
		}
		message.ReasoningContent = &reasoning
		if body, err = ojson.SetBytes(body, fmt.Sprintf("choices.%d.message.reasoning_content", pos), reasoning); err != nil {
			return nil, err
		}
	}
	return body, nil
}
