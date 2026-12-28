package assistant

import (
	"context"
	"reflect"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/snapshot"
)

func replaceAssistantTestChannels(t *testing.T, channels ...model.Channel) {
	t.Helper()
	previous := snapshot.Channels.GetAll()
	next := make(map[int]model.Channel, len(channels))
	for _, channel := range channels {
		next[channel.ID] = channel
	}
	snapshot.Channels.ReplaceAll(next)
	t.Cleanup(func() {
		snapshot.Channels.ReplaceAll(previous)
	})
}

func TestAssistantListTargetsFiltersEnabledChatChannelsAndServedModels(t *testing.T) {
	replaceAssistantTestChannels(t,
		model.Channel{
			ID: 101, Name: "DeepSeek 主渠道", Type: model.ChannelTypeOpenAIChat, Enabled: true,
			SelectedModels: []string{"deepseek-chat", "deepseek-reasoner"},
			ModelMapping:   map[string]string{"ds-chat": "deepseek-chat", "not-selected": "hidden-model"},
		},
		model.Channel{
			ID: 102, Name: "DeepSeek 自定义", Type: model.ChannelTypeCustomOpenAIChat, Enabled: true,
			SelectedModels: []string{"deepseek-v4"},
			ModelMapping:   map[string]string{"ds-v4-alias": "deepseek-v4"},
		},
		model.Channel{
			ID: 103, Name: "Responses", Type: model.ChannelTypeOpenAIResponse, Enabled: true,
			SelectedModels: []string{"gpt-5"},
		},
		model.Channel{
			ID: 104, Name: "Anthropic", Type: model.ChannelTypeAnthropic, Enabled: true,
			SelectedModels: []string{"claude-sonnet-4"},
		},
		model.Channel{
			ID: 105, Name: "Gemini", Type: model.ChannelTypeGemini, Enabled: true,
			SelectedModels: []string{"gemini-2.5-pro"},
		},
		model.Channel{
			ID: 106, Name: "Disabled", Type: model.ChannelTypeOpenAIChat, Enabled: false,
			SelectedModels: []string{"disabled-model"},
		},
		model.Channel{
			ID: 107, Name: "Embedding", Type: model.ChannelTypeOpenAIEmbedding, Enabled: true,
			SelectedModels: []string{"text-embedding-3"},
		},
		model.Channel{
			ID: 108, Name: "SystemOne", Type: model.ChannelTypeSystemOne, Enabled: true,
			SelectedModels: []string{"system-one"},
		},
		model.Channel{
			ID: 109, Name: "Decisions", Type: model.ChannelTypeOpenAIDecisions, Enabled: true,
			SelectedModels: []string{"decision-model"},
		},
		model.Channel{
			ID: 110, Name: "Moderation", Type: model.ChannelTypeOpenAIModeration, Enabled: true,
			SelectedModels: []string{"omni-moderation"},
		},
		model.Channel{
			ID: 111, Name: "Retired", Type: model.ChannelType(4), Enabled: true,
			SelectedModels: []string{"retired-model"},
		},
		model.Channel{
			ID: 0, Name: "Unsaved", Type: model.ChannelTypeOpenAIChat, Enabled: true,
			SelectedModels: []string{"unsaved-model"},
		},
	)

	got, err := ListTargets(context.Background())
	if err != nil {
		t.Fatalf("ListTargets() error = %v", err)
	}
	want := []Target{
		{ChannelID: 101, ChannelName: "DeepSeek 主渠道", Model: "deepseek-chat", Protocol: "openai-chat"},
		{ChannelID: 101, ChannelName: "DeepSeek 主渠道", Model: "deepseek-reasoner", Protocol: "openai-chat"},
		{ChannelID: 101, ChannelName: "DeepSeek 主渠道", Model: "ds-chat", Protocol: "openai-chat"},
		{ChannelID: 102, ChannelName: "DeepSeek 自定义", Model: "deepseek-v4", Protocol: "openai-chat"},
		{ChannelID: 102, ChannelName: "DeepSeek 自定义", Model: "ds-v4-alias", Protocol: "openai-chat"},
		{ChannelID: 103, ChannelName: "Responses", Model: "gpt-5", Protocol: "openai-responses"},
		{ChannelID: 104, ChannelName: "Anthropic", Model: "claude-sonnet-4", Protocol: "anthropic-messages"},
		{ChannelID: 105, ChannelName: "Gemini", Model: "gemini-2.5-pro", Protocol: "gemini-generate-content"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ListTargets() = %#v, want %#v", got, want)
	}
}

func TestAssistantListTargetsHonorsAliasOnlyAndLegacySelection(t *testing.T) {
	replaceAssistantTestChannels(t,
		model.Channel{
			ID: 201, Name: "AliasOnly", Type: model.ChannelTypeOpenAIChat, Enabled: true,
			SelectedModels:        []string{"wire-base"},
			ModelMapping:          map[string]string{"alias-a": "wire-base", "alias-other": "not-selected"},
			ModelMappingAliasOnly: []string{"alias-a"},
		},
		model.Channel{
			ID: 202, Name: "LegacyCSV", Type: model.ChannelTypeOpenAIChat, Enabled: true,
			Model: "legacy-a,legacy-b", CustomModel: "legacy-c",
		},
		model.Channel{
			ID: 203, Name: "NoModels", Type: model.ChannelTypeOpenAIChat, Enabled: true,
		},
		model.Channel{
			ID: 204, Name: "DiscoveredOnly", Type: model.ChannelTypeOpenAIChat, Enabled: true,
			DiscoveredModels: []string{"discovered-a"},
		},
	)

	got, err := ListTargets(context.Background())
	if err != nil {
		t.Fatalf("ListTargets() error = %v", err)
	}
	want := []Target{
		{ChannelID: 201, ChannelName: "AliasOnly", Model: "alias-a", Protocol: "openai-chat"},
		{ChannelID: 202, ChannelName: "LegacyCSV", Model: "legacy-a", Protocol: "openai-chat"},
		{ChannelID: 202, ChannelName: "LegacyCSV", Model: "legacy-b", Protocol: "openai-chat"},
		{ChannelID: 202, ChannelName: "LegacyCSV", Model: "legacy-c", Protocol: "openai-chat"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ListTargets() = %#v, want %#v", got, want)
	}
}

func TestAssistantListTargetsReturnsNonNilEmptySlice(t *testing.T) {
	replaceAssistantTestChannels(t)
	got, err := ListTargets(context.Background())
	if err != nil {
		t.Fatalf("ListTargets() error = %v", err)
	}
	if got == nil {
		t.Fatal("ListTargets() returned nil slice, want non-nil empty slice")
	}
	if len(got) != 0 {
		t.Fatalf("ListTargets() = %#v, want empty", got)
	}
}
