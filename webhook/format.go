package webhook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// FormatOptions carries optional formatter configuration. Zero values use
// defaults (current UTC timestamp, no PagerDuty routing/dedup keys).
type FormatOptions struct {
	Timestamp  time.Time
	RoutingKey string // PagerDuty Events API v2 routing_key
	DedupKey   string // optional PagerDuty dedup_key
}

// Format encodes an event payload for target: "generic" (default when empty),
// "slack", "discord", "teams", or "pagerduty".
func Format(target, event string, data json.RawMessage) ([]byte, error) {
	return FormatWithOptions(target, event, data, FormatOptions{})
}

// FormatWithOptions encodes an event payload for target using explicit
// timestamp and target-specific options such as PagerDuty routing_key.
func FormatWithOptions(target, event string, data json.RawMessage, opts FormatOptions) ([]byte, error) {
	if event == "" {
		return nil, fmt.Errorf("webhook: format: empty event")
	}
	if len(bytes.TrimSpace(data)) == 0 {
		data = json.RawMessage("{}")
	} else if !json.Valid(data) {
		return nil, fmt.Errorf("webhook: format: invalid JSON data")
	}
	ts := opts.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	} else {
		ts = ts.UTC()
	}

	switch strings.ToLower(strings.TrimSpace(target)) {
	case "", "generic":
		return formatGeneric(event, ts, data)
	case "slack":
		return formatSlack(event, data)
	case "discord":
		return formatDiscord(event, ts, data)
	case "teams":
		return formatTeams(event, data)
	case "pagerduty":
		return formatPagerDuty(event, ts, data, opts)
	default:
		return nil, fmt.Errorf("webhook: unknown format target %q (want generic|slack|discord|teams|pagerduty)", target)
	}
}

type genericEnvelope struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

func formatGeneric(event string, ts time.Time, data json.RawMessage) ([]byte, error) {
	return json.Marshal(genericEnvelope{
		Type:      event,
		Timestamp: ts.Format(time.RFC3339Nano),
		Data:      data,
	})
}

type kvField struct {
	Name  string
	Value string
}

type eventMeta struct {
	targetURL  string
	summary    string
	fields     []kvField
	diff       string
	routingKey string
	isFailure  bool
}

func extractEventMeta(event string, data json.RawMessage) eventMeta {
	m := eventMeta{
		isFailure: strings.HasSuffix(event, ".failed"),
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err == nil && obj != nil {
		str := func(k string) string {
			v, _ := obj[k].(string)
			return strings.TrimSpace(v)
		}
		switch {
		case str("url") != "":
			m.targetURL = str("url")
			m.fields = append(m.fields, kvField{Name: "URL", Value: m.targetURL})
		case str("seed_url") != "":
			m.targetURL = str("seed_url")
			m.fields = append(m.fields, kvField{Name: "Seed URL", Value: m.targetURL})
		case str("target") != "":
			m.targetURL = str("target")
			m.fields = append(m.fields, kvField{Name: "Target", Value: m.targetURL})
		}
		if v := str("name"); v != "" {
			m.fields = append(m.fields, kvField{Name: "Name", Value: v})
		}
		if v := str("run_id"); v != "" {
			m.fields = append(m.fields, kvField{Name: "Run", Value: v})
		}
		if v := str("status"); v != "" {
			m.fields = append(m.fields, kvField{Name: "Status", Value: v})
		}
		if v := str("error"); v != "" {
			m.fields = append(m.fields, kvField{Name: "Error", Value: v})
		}
		if v, ok := obj["diff"].(string); ok && v != "" {
			m.diff = v
		}
		if v := str("routing_key"); v != "" {
			m.routingKey = v
		}
	}
	if m.targetURL != "" {
		m.summary = fmt.Sprintf("Magpie %s: %s", event, m.targetURL)
	} else {
		m.summary = fmt.Sprintf("Magpie %s", event)
	}
	return m
}

func capText(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(r[:maxRunes])
	}
	return string(r[:maxRunes-1]) + "…"
}

type slackText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type slackBlock struct {
	Type string    `json:"type"`
	Text slackText `json:"text"`
}

type slackPayload struct {
	Text   string       `json:"text"`
	Blocks []slackBlock `json:"blocks"`
}

func formatSlack(event string, data json.RawMessage) ([]byte, error) {
	meta := extractEventMeta(event, data)
	var lines []string
	for _, f := range meta.fields {
		lines = append(lines, fmt.Sprintf("*%s:* %s", f.Name, f.Value))
	}
	if meta.diff != "" {
		lines = append(lines, "```"+capText(meta.diff, 2400)+"```")
	}
	if len(lines) == 0 {
		lines = append(lines, "```"+capText(string(data), 2400)+"```")
	}
	return json.Marshal(slackPayload{
		Text: capText(meta.summary, 3000),
		Blocks: []slackBlock{
			{
				Type: "header",
				Text: slackText{Type: "plain_text", Text: capText("Magpie: "+event, 150)},
			},
			{
				Type: "section",
				Text: slackText{Type: "mrkdwn", Text: capText(strings.Join(lines, "\n"), 3000)},
			},
		},
	})
}

type discordField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline"`
}

type discordEmbed struct {
	Title       string         `json:"title"`
	Description string         `json:"description,omitempty"`
	Color       int            `json:"color"`
	Fields      []discordField `json:"fields,omitempty"`
	Timestamp   string         `json:"timestamp"`
}

type discordPayload struct {
	Content string         `json:"content"`
	Embeds  []discordEmbed `json:"embeds"`
}

func formatDiscord(event string, ts time.Time, data json.RawMessage) ([]byte, error) {
	meta := extractEventMeta(event, data)
	color := 3447003 // #3498DB
	if meta.isFailure {
		color = 15158332 // #E74C3C
	}
	var fields []discordField
	for _, f := range meta.fields {
		fields = append(fields, discordField{
			Name:   capText(f.Name, 256),
			Value:  capText(f.Value, 1024),
			Inline: true,
		})
	}
	desc := ""
	if meta.diff != "" {
		desc = "```" + capText(meta.diff, 3800) + "```"
	} else if len(fields) == 0 {
		desc = "```" + capText(string(data), 3800) + "```"
	}
	return json.Marshal(discordPayload{
		Content: capText(meta.summary, 2000),
		Embeds: []discordEmbed{
			{
				Title:       capText("Magpie: "+event, 256),
				Description: desc,
				Color:       color,
				Fields:      fields,
				Timestamp:   ts.Format(time.RFC3339),
			},
		},
	})
}

type teamsFact struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type teamsSection struct {
	ActivityTitle    string      `json:"activityTitle"`
	ActivitySubtitle string      `json:"activitySubtitle,omitempty"`
	Facts            []teamsFact `json:"facts,omitempty"`
	Text             string      `json:"text,omitempty"`
}

type teamsMessageCard struct {
	Type       string         `json:"@type"`
	Context    string         `json:"@context"`
	ThemeColor string         `json:"themeColor"`
	Summary    string         `json:"summary"`
	Sections   []teamsSection `json:"sections"`
}

func formatTeams(event string, data json.RawMessage) ([]byte, error) {
	meta := extractEventMeta(event, data)
	color := "0076D7"
	if meta.isFailure {
		color = "D13438"
	}
	var facts []teamsFact
	for _, f := range meta.fields {
		facts = append(facts, teamsFact(f))
	}
	text := ""
	if meta.diff != "" {
		text = "```" + capText(meta.diff, 3800) + "```"
	}
	return json.Marshal(teamsMessageCard{
		Type:       "MessageCard",
		Context:    "http://schema.org/extensions",
		ThemeColor: color,
		Summary:    meta.summary,
		Sections: []teamsSection{
			{
				ActivityTitle:    "Magpie: " + event,
				ActivitySubtitle: meta.targetURL,
				Facts:            facts,
				Text:             text,
			},
		},
	})
}

type pagerDutyPayload struct {
	Summary       string          `json:"summary"`
	Source        string          `json:"source"`
	Severity      string          `json:"severity"`
	Timestamp     string          `json:"timestamp"`
	Component     string          `json:"component"`
	CustomDetails json.RawMessage `json:"custom_details"`
}

type pagerDutyEvent struct {
	RoutingKey  string           `json:"routing_key"`
	EventAction string           `json:"event_action"`
	DedupKey    string           `json:"dedup_key,omitempty"`
	Payload     pagerDutyPayload `json:"payload"`
}

func formatPagerDuty(event string, ts time.Time, data json.RawMessage, opts FormatOptions) ([]byte, error) {
	meta := extractEventMeta(event, data)
	routingKey := opts.RoutingKey
	if routingKey == "" {
		routingKey = meta.routingKey
	}
	severity := "info"
	if meta.isFailure {
		severity = "error"
	}
	source := meta.targetURL
	if source == "" {
		source = "magpie"
	}
	return json.Marshal(pagerDutyEvent{
		RoutingKey:  routingKey,
		EventAction: "trigger",
		DedupKey:    opts.DedupKey,
		Payload: pagerDutyPayload{
			Summary:       capText(meta.summary, 1024),
			Source:        source,
			Severity:      severity,
			Timestamp:     ts.Format(time.RFC3339),
			Component:     "magpie",
			CustomDetails: data,
		},
	})
}
