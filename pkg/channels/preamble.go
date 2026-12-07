package channels

import (
	"regexp"
	"strings"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/commands"
	"github.com/sipeed/picoclaw/pkg/constants"
)

const OutboundKindPreamble = "preamble"

var preambleMediaTag = regexp.MustCompile(`(?i)\[(?:media only|empty message|image|photo|file|video|sticker)(?::[^\]]*)?\]`)

func IsPreamble(msg bus.OutboundMessage) bool {
	return msg.Context.Raw["outbound_kind"] == OutboundKindPreamble
}

// PreambleRequestText identifies ordinary user text without sending channel
// context or media annotations to the model.
func PreambleRequestText(msg bus.InboundMessage) string {
	if msg.Channel == "" || msg.ChatID == "" || constants.IsInternalChannel(msg.Channel) ||
		msg.Channel == "mqtt" || strings.HasPrefix(msg.ChatID, "mqtt:") {
		return ""
	}
	text := msg.Content
	if msg.AuthoredText != nil {
		text = *msg.AuthoredText
	} else if msg.PrivateChat != nil {
		text = msg.PrivateChat.Text
	}
	if audioAnnotationRe.MatchString(text) || commands.HasCommandPrefix(text) {
		return ""
	}
	return strings.TrimSpace(preambleMediaTag.ReplaceAllString(text, ""))
}
