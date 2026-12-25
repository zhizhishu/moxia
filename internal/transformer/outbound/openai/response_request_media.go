package openai

import "github.com/zhizhishu/moxia/internal/transformer/model"

// convertFileToInputFile rebuilds the internal "file" content part into a Codex
// / OpenAI Responses `input_file` item, mirroring the input_image handling. It
// preserves base64 data, remote url, file id and filename. Returns nil when the
// part carries no usable file reference.
func convertFileToInputFile(p model.MessageContentPart) *ResponsesItem {
	if p.File == nil {
		return nil
	}
	file := p.File

	item := &ResponsesItem{Type: "input_file"}
	has := false
	if file.Filename != "" {
		item.Filename = &file.Filename
		has = true
	}
	if file.FileData != "" {
		data := file.FileData
		item.FileData = &data
		has = true
	}
	if file.FileURL != "" {
		url := file.FileURL
		item.FileURL = &url
		has = true
	}
	if file.FileID != "" {
		id := file.FileID
		item.FileID = &id
		has = true
	}
	if !has {
		return nil
	}
	return item
}

// convertAudioToInputAudio rebuilds the internal "input_audio" content part into
// an OpenAI Responses `input_audio` item, mirroring the input_image / input_file
// handling. Internal audio (carried as model.Audio by chat / gemini inbounds)
// holds base64 data and a format; without this the audio is silently dropped on
// the way out to a Responses upstream. Returns nil when no audio data is present.
func convertAudioToInputAudio(p model.MessageContentPart) *ResponsesItem {
	if p.Audio == nil || p.Audio.Data == "" {
		return nil
	}
	return &ResponsesItem{
		Type: "input_audio",
		InputAudio: &ResponsesInputAudio{
			Data:   p.Audio.Data,
			Format: p.Audio.Format,
		},
	}
}
