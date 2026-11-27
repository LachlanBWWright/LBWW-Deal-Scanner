package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

const maxAgentImportBytes = 256 * 1024

var agentAttachmentClient = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
	return fmt.Errorf("attachment redirects are not supported")
}}

func readAgentJSON(reader io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxAgentImportBytes+1))
	if err != nil {
		return "", fmt.Errorf("could not read JSON file")
	}
	if len(data) > maxAgentImportBytes {
		return "", fmt.Errorf("JSON exceeds 256 KiB")
	}
	return string(data), nil
}

func loadAgentImport(ctx context.Context, resolved *discordgo.ApplicationCommandInteractionDataResolved, options map[string]*discordgo.ApplicationCommandInteractionDataOption, client *http.Client) (string, error) {
	text, file := options["json"], options["file"]
	if (text == nil) == (file == nil) {
		return "", fmt.Errorf("provide exactly one of json or file")
	}
	if text != nil {
		return readAgentJSON(strings.NewReader(text.StringValue()))
	}
	if file == nil || resolved == nil {
		return "", fmt.Errorf("attachment could not be resolved")
	}
	encoded, err := json.Marshal(file.Value)
	if err != nil {
		return "", fmt.Errorf("invalid attachment ID")
	}
	var id string
	if err := json.Unmarshal(encoded, &id); err != nil {
		return "", fmt.Errorf("invalid attachment ID")
	}
	attachment := resolved.Attachments[id]
	if attachment == nil {
		return "", fmt.Errorf("attachment could not be resolved")
	}
	if attachment.Size > maxAgentImportBytes || attachment.Size < 0 {
		return "", fmt.Errorf("JSON exceeds 256 KiB")
	}
	if !strings.HasSuffix(strings.ToLower(attachment.Filename), ".json") {
		return "", fmt.Errorf("attach a .json file")
	}
	location, err := url.Parse(attachment.URL)
	if err != nil || location.Scheme != "https" || location.User != nil || location.Port() != "" || (location.Hostname() != "cdn.discordapp.com" && location.Hostname() != "media.discordapp.net") || (!strings.HasPrefix(location.Path, "/attachments/") && !strings.HasPrefix(location.Path, "/ephemeral-attachments/")) {
		return "", fmt.Errorf("attachment must be hosted by Discord")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
	if err != nil {
		return "", fmt.Errorf("could not request attachment")
	}
	response, err := client.Do(request)
	if err != nil || response == nil || response.Body == nil {
		return "", fmt.Errorf("could not download attachment; reattach the file and retry")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("attachment download returned HTTP %d", response.StatusCode)
	}
	return readAgentJSON(response.Body)
}
