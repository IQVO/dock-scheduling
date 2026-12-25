package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

// tracerName is the OTel instrumentation scope for A2A skill spans, mirroring
// the MCP adapter's mcp.tool spans.
const tracerName = "github.com/claudioed/dock-scheduling/internal/adapters/inbound/a2a"

// Skill ids advertised on the Agent Card (see Card). They are part of the
// fleet's wave-1 surface contract: a rename needs a controller ruling.
const (
	skillAppointmentOptions = "appointment_options"
	skillBookOrReschedule   = "book_or_reschedule_appointment"
)

// skillRequest is the wire contract of every skill call: the first message
// part carries (as a Data part, or a Text part holding the same JSON) the
// skill id and its arguments. Strict on purpose -- an agent client is
// machine-to-machine, so unknown fields are rejected, never ignored: a
// misspelled name like "minuts" must not silently drop an optional argument.
// (Go's encoding/json matches field names case-insensitively, so "doorcode"
// still reaches doorCode; only genuinely unknown names are refused.)
type skillRequest struct {
	Skill     string          `json:"skill"`
	Arguments json.RawMessage `json:"arguments"`
}

// answer maps one incoming message to a skill and returns the agent's reply
// Message. It is the whole executor body: this is a message-only agent, so a
// skill run is exactly one request mapped to one answer (ADR 0015).
func answer(ctx context.Context, deps Deps, ec *a2asrv.ExecutorContext) a2a.Event {
	req, prob := parseSkillRequest(ec)
	if prob != nil {
		return reply(ec, envelope{Skill: "", Problem: prob}, prob.summary())
	}

	skill := spanSkill(req.Skill)
	ctx, span := otel.Tracer(tracerName).Start(ctx, "a2a.skill "+skill)
	defer span.End()
	span.SetAttributes(attribute.String("a2a.skill", skill))

	dto, prob := run(ctx, deps, req)
	if prob != nil {
		span.RecordError(errors.New(prob.Title))
		span.SetStatus(codes.Error, prob.Title)
		return reply(ec, envelope{Skill: req.Skill, Problem: prob}, prob.summary())
	}
	return reply(ec, envelope{Skill: req.Skill, Data: dto}, dto.Summary())
}

// spanSkill is the skill id a span may carry: a client chooses the id, so an
// unknown one never reaches the span name or its attributes.
func spanSkill(id string) string {
	switch id {
	case skillAppointmentOptions, skillBookOrReschedule:
		return id
	}
	return "unknown"
}

// run dispatches one validated request to its skill.
func run(ctx context.Context, deps Deps, req skillRequest) (skillDTO, *problem) {
	switch req.Skill {
	case skillAppointmentOptions:
		data, prob := deps.appointmentOptions(ctx, req.Arguments)
		if prob != nil {
			return skillDTO{}, prob
		}
		return skillDTO{AppointmentOptions: &data, summary: data.summary()}, nil
	case skillBookOrReschedule:
		data, prob := deps.bookOrReschedule(ctx, req.Arguments)
		if prob != nil {
			return skillDTO{}, prob
		}
		return skillDTO{AppointmentChange: &data, summary: data.summary()}, nil
	default:
		return skillDTO{}, problemUnknownSkill(req.Skill)
	}
}

// reply builds the agent Message for one skill run: a Data part carrying the
// structured envelope and a Text part carrying the one-line summary, bound to
// the caller's context (and task, when the client referenced one).
func reply(ec *a2asrv.ExecutorContext, env envelope, summary string) a2a.Event {
	return a2a.NewMessageForTask(a2a.MessageRoleAgent, ec, a2a.NewDataPart(env), a2a.NewTextPart(summary))
}

// parseSkillRequest extracts the skillRequest from the message's first part. A
// Data part (or a Text part holding the same JSON object) is accepted;
// anything else is a request-shape problem, answered -- not raised -- because
// a malformed delegation is a business answer for the calling agent, not a
// transport failure.
func parseSkillRequest(ec *a2asrv.ExecutorContext) (skillRequest, *problem) {
	msg := ec.Message
	if msg == nil || len(msg.Parts) == 0 {
		return skillRequest{}, problemMalformedRequest("the message carries no parts")
	}
	raw, err := partJSON(msg.Parts[0])
	if err != nil {
		return skillRequest{}, problemMalformedRequest(fmt.Sprintf("the first message part is not a skill request: %v", err))
	}
	var req skillRequest
	if err := decodeStrict(raw, &req); err != nil {
		return skillRequest{}, problemMalformedRequest(fmt.Sprintf("the skill request is not valid: %v", err))
	}
	if req.Skill == "" {
		return skillRequest{}, problemMalformedRequest(`the skill request carries no "skill" field`)
	}
	return req, nil
}

// partJSON renders one part's content as the JSON bytes of a skill request.
func partJSON(part *a2a.Part) ([]byte, error) {
	switch content := part.Content.(type) {
	case a2a.Data:
		return json.Marshal(content.Value)
	case a2a.Text:
		return []byte(string(content)), nil
	default:
		return nil, errors.New("expected a data part (or a text part holding the skill JSON)")
	}
}

// decodeStrict decodes one JSON document into dst, rejecting unknown fields
// and trailing data. Absent arguments decode as the empty object so each
// skill's own required-argument checks produce the specific problem.
func decodeStrict(raw []byte, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the JSON document")
	}
	return nil
}

// decodeArguments strictly decodes a skill's arguments into dst and answers a
// 400 invalid-argument problem for an unknown name, a wrong type or trailing
// data. what names the skill (or operation) in the refusal.
func decodeArguments(raw json.RawMessage, dst any, what string) *problem {
	if err := decodeStrict(raw, dst); err != nil {
		return problemInvalidArgument(fmt.Sprintf("arguments of %s: %v", what, err))
	}
	return nil
}

// parseTimestamp reads a mandatory RFC 3339 argument and answers it in UTC.
func parseTimestamp(name, value string) (time.Time, error) {
	if strings.TrimSpace(value) == "" {
		return time.Time{}, argError("%s is required (RFC 3339)", name)
	}
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, argError("%s must be an RFC 3339 timestamp, got %q", name, value)
	}
	return t.UTC(), nil
}

// requireText refuses a blank mandatory text argument.
func requireText(name, value string) error {
	if strings.TrimSpace(value) == "" {
		return argError("%s is required", name)
	}
	return nil
}
