package xai

import (
	"testing"

	"github.com/QuantumNous/new-api/relay/channel/openai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConvertClaudeRequestToChatCompletions(t *testing.T) {
	maxTokens := uint(1024)
	stream := true
	info := &relaycommon.RelayInfo{
		IsStream: true,
		ChannelMeta: &relaycommon.ChannelMeta{
			UpstreamModelName:    "grok-4.7",
			SupportStreamOptions: true,
		},
	}
	request := &dto.ClaudeRequest{
		Model:     "grok-4.7",
		MaxTokens: &maxTokens,
		Stream:    &stream,
		Messages: []dto.ClaudeMessage{
			{Role: "user", Content: "hello"},
		},
	}

	converted, err := (&Adaptor{}).ConvertClaudeRequest(nil, info, request)
	require.NoError(t, err)
	chat, ok := converted.(*dto.GeneralOpenAIRequest)
	require.True(t, ok)
	assert.Equal(t, "grok-4.7", chat.Model)
	require.Len(t, chat.Messages, 1)
	assert.Equal(t, "user", chat.Messages[0].Role)
	assert.Equal(t, "hello", chat.Messages[0].StringContent())
	require.NotNil(t, chat.MaxTokens)
	assert.Equal(t, uint(1024), *chat.MaxTokens)
	require.NotNil(t, chat.Stream)
	assert.True(t, *chat.Stream)
	require.NotNil(t, chat.StreamOptions)
	assert.True(t, chat.StreamOptions.IncludeUsage)
}

func TestGetRequestURLRewritesClaudeMessages(t *testing.T) {
	adaptor := &Adaptor{}
	info := &relaycommon.RelayInfo{
		RelayFormat:    types.RelayFormatClaude,
		RequestURLPath: "/v1/messages?beta=true",
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelBaseUrl: "https://api.x.ai",
			ChannelType:    48,
		},
	}

	got, err := adaptor.GetRequestURL(info)
	require.NoError(t, err)
	assert.Equal(t, "https://api.x.ai/v1/chat/completions", got)

	info.RelayFormat = types.RelayFormatOpenAI
	info.RequestURLPath = "/v1/chat/completions"
	got, err = adaptor.GetRequestURL(info)
	require.NoError(t, err)
	assert.Equal(t, "https://api.x.ai/v1/chat/completions", got)

	info.RelayFormat = types.RelayFormatClaude
	info.RelayMode = relayconstant.RelayModeResponses
	info.RequestURLPath = "/v1/responses"
	got, err = adaptor.GetRequestURL(info)
	require.NoError(t, err)
	assert.Equal(t, "https://api.x.ai/v1/responses", got)
}

func TestConvertClaudeRequestOmitsStopForReasoningModels(t *testing.T) {
	info := &relaycommon.RelayInfo{
		ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "grok-4.7"},
	}
	request := &dto.ClaudeRequest{
		Model:         "grok-4.7",
		StopSequences: []string{"</severity>"},
		Messages: []dto.ClaudeMessage{
			{Role: "user", Content: "hello"},
		},
	}

	converted, err := (&Adaptor{}).ConvertClaudeRequest(nil, info, request)
	require.NoError(t, err)
	chat, ok := converted.(*dto.GeneralOpenAIRequest)
	require.True(t, ok)
	assert.Nil(t, chat.Stop)

	info.UpstreamModelName = "grok-2-vision-1212"
	request.Model = "grok-2-vision-1212"
	converted, err = (&Adaptor{}).ConvertClaudeRequest(nil, info, request)
	require.NoError(t, err)
	chat, ok = converted.(*dto.GeneralOpenAIRequest)
	require.True(t, ok)
	assert.Equal(t, []string{"</severity>"}, chat.Stop)
}

func TestNormalizeXAIChatUsageUsesTotalMinusPrompt(t *testing.T) {
	usage := &dto.Usage{
		PromptTokens:     1216,
		CompletionTokens: 1,
		TotalTokens:      1256,
		CompletionTokenDetails: dto.OutputTokenDetails{
			ReasoningTokens: 31,
		},
	}
	openai.NormalizeXAIChatUsage(usage)
	assert.Equal(t, 40, usage.CompletionTokens)
	assert.Equal(t, 9, usage.CompletionTokenDetails.TextTokens)

	estimated := &dto.Usage{PromptTokens: 10, CompletionTokens: 4, TotalTokens: 0}
	openai.NormalizeXAIChatUsage(estimated)
	assert.Equal(t, 4, estimated.CompletionTokens)
	openai.NormalizeXAIChatUsage(nil)
}
