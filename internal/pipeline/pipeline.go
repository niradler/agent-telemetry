package pipeline

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/niradler/agent-telemetry/internal/config"
)

const maxBatchBytes = 16 << 20

type Request interface {
	UnmarshalProto([]byte) error
	UnmarshalJSON([]byte) error
	MarshalJSON() ([]byte, error)
	MarshalProto() ([]byte, error)
}

func NewRequest(signal config.Signal) Request {
	switch signal {
	case config.Logs:
		return plogotlp.NewExportRequest()
	case config.Metrics:
		return pmetricotlp.NewExportRequest()
	default:
		return ptraceotlp.NewExportRequest()
	}
}

func Decode(signal config.Signal, body []byte, isJSON bool) ([]byte, error) {
	req := NewRequest(signal)
	var err error
	if isJSON {
		err = req.UnmarshalJSON(body)
	} else {
		err = req.UnmarshalProto(body)
	}
	if err != nil {
		return nil, fmt.Errorf("decode OTLP %s: %w", signal, err)
	}
	return req.MarshalJSON()
}

var identityName = regexp.MustCompile(`(?i)^(user|enduser|organization)\.|(^|[._])account_(id|uuid)$`)

var sensitiveName = regexp.MustCompile(`(?i)(^|[._])(prompt|prompts|completion|messages|instructions|input|output|response|result|args|arguments|parameters|text|content|command|body|message|error|toolcalls|tool_calls|object|reasoning|value|values|context|preview|reason|origin|query|url|url\.full|address|path|directory|cwd|stdout|stderr|argv|stacktrace|email)(\.\d+)*$`)

var droppedFields = []string{"body", "description", "message", "events", "links", "traceState", "schemaUrl", "exemplars", "metadata", "severityText", "entityRefs", "droppedAttributesCount"}

var scalarTypes = []string{"stringValue", "intValue", "doubleValue", "boolValue"}

var metricKinds = []string{"gauge", "sum", "histogram", "exponentialHistogram", "summary"}

type object = map[string]any

func array(m object, k string) []any { a, _ := m[k].([]any); return a }

func str(m object, k string) string { s, _ := m[k].(string); return s }

func obj(v any) object { m, _ := v.(object); return m }

func attribute(key, value string) object {
	return object{"key": key, "value": object{"stringValue": value}}
}

type filter struct {
	keep, redact []string
	pii          []config.Scrubber
}

func (f filter) scrub(s string) string {
	for _, p := range f.pii {
		s = p.Re.ReplaceAllString(s, "[pii:"+p.Name+"]")
	}
	return s
}

func sensitive(key string) bool {
	return identityName.MatchString(key) || sensitiveName.MatchString(key)
}

func (f filter) allowed(key string) bool {
	return !config.IsSecretKey(key) && !slices.Contains(f.redact, key) && (!sensitive(key) || slices.Contains(f.keep, key))
}

func (f filter) clean(m object) {
	for _, key := range droppedFields {
		delete(m, key)
	}
	if _, span := m["spanId"]; span {
		if name, ok := m["name"].(string); ok {
			m["name"] = f.scrub(name)
		}
	}
	for k, v := range m {
		if k == "attributes" || k == "filteredAttributes" {
			m[k] = f.attributes(array(m, k))
			continue
		}
		switch sub := v.(type) {
		case object:
			f.clean(sub)
		case []any:
			for _, el := range sub {
				if child := obj(el); child != nil {
					f.clean(child)
				}
			}
		}
	}
}

func (f filter) attributes(in []any) []any {
	out := []any{}
	present := map[string]bool{}
	for _, a := range in {
		present[str(obj(a), "key")] = true
	}
	for _, a := range in {
		key := str(obj(a), "key")
		value := obj(obj(a)["value"])
		if key == "tool_parameters" && !slices.Contains(f.redact, key) {
			out = append(out, f.attributes(toolContext(str(value, "stringValue"), present))...)
		}
		if !f.allowed(key) || len(value) != 1 {
			continue
		}
		for typ, val := range value {
			if slices.Contains(scalarTypes, typ) && len(str(value, "stringValue")) <= 256 {
				if s, ok := val.(string); ok && typ == "stringValue" {
					val = f.scrub(s)
				}
				out = append(out, object{"key": key, "value": object{typ: val}})
			}
		}
	}
	return out
}

var toolContextKeys = [][2]string{{"mcp_server_name", "mcp_server.name"}, {"mcp_tool_name", "mcp_tool.name"}, {"skill_name", "skill.name"}, {"subagent_type", "agent_type"}}

func toolContext(raw string, present map[string]bool) []any {
	var params map[string]any
	if json.Unmarshal([]byte(raw), &params) != nil {
		return nil
	}
	out := []any{}
	for _, pair := range toolContextKeys {
		if v, ok := params[pair[0]].(string); ok && v != "" && !present[pair[1]] {
			out = append(out, attribute(pair[1], v))
		}
	}
	return out
}

func eventName(item object) string {
	for _, k := range []string{"name", "eventName"} {
		if s := str(item, k); s != "" {
			return s
		}
	}
	for _, v := range array(item, "attributes") {
		if k := str(obj(v), "key"); k == "event.name" || k == "event_name" {
			return str(obj(obj(v)["value"]), "stringValue")
		}
	}
	return ""
}

func layout(signal config.Signal) (suffix, records string) {
	switch signal {
	case config.Traces:
		return "Spans", "spans"
	case config.Logs:
		return "Logs", "logRecords"
	default:
		return "Metrics", "metrics"
	}
}

func Process(c config.Config, raw []byte, agent config.Agent, signal config.Signal, d config.Destination) ([]byte, int, error) {
	redact := append(slices.Clone(c.Redact), d.Redact...)
	pii, err := c.PII.Scrubbers()
	if err != nil {
		return nil, 0, err
	}
	f := filter{keep: c.Keep, redact: redact, pii: pii}
	var root object
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&root); err != nil {
		return nil, 0, fmt.Errorf("parse OTLP JSON: %w", err)
	}
	suffix, records := layout(signal)
	count := 0
	for _, v := range array(root, "resource"+suffix) {
		group := obj(v)
		group["resource"] = object{"attributes": resourceAttributes(c, agent, d, redact)}
		delete(group, "schemaUrl")
		for _, s := range array(group, "scope"+suffix) {
			scope := obj(s)
			delete(scope, "schemaUrl")
			delete(scope, "scope")
			kept := []any{}
			for _, r := range array(scope, records) {
				item := obj(r)
				name := eventName(item)
				if !config.Matches(c.Events, name) || !config.Matches(d.Events, name) {
					continue
				}
				f.clean(item)
				enrich(c, item, agent, signal, name, redact)
				kept = append(kept, item)
				count++
			}
			scope[records] = kept
		}
	}
	if count == 0 {
		return nil, 0, nil
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, 0, fmt.Errorf("encode processed batch: %w", err)
	}
	if len(out) > maxBatchBytes {
		return nil, 0, errors.New("processed batch exceeds 16 MiB")
	}
	return out, count, nil
}

func resourceAttributes(c config.Config, agent config.Agent, d config.Destination, redact []string) []any {
	attrs := []any{attribute("service.name", agent.ServiceName())}
	if c.Device != "" && !slices.Contains(redact, "host.name") {
		attrs = append(attrs, attribute("host.name", c.Device))
	}
	for k, value := range c.Attributes {
		if _, overridden := d.Attributes[k]; !overridden && !slices.Contains(redact, "custom."+k) {
			attrs = append(attrs, attribute("custom."+k, value))
		}
	}
	for k, value := range d.Attributes {
		if !slices.Contains(redact, "custom."+k) {
			attrs = append(attrs, attribute("custom."+k, value))
		}
	}
	return attrs
}

func enrich(c config.Config, item object, agent config.Agent, signal config.Signal, name string, redact []string) {
	for _, rule := range c.Rules {
		if rule.Agent != "" && rule.Agent != agent || rule.Event != "" && rule.Event != name {
			continue
		}
		for key, val := range rule.Add {
			if slices.Contains(redact, "custom."+key) {
				continue
			}
			if signal != config.Metrics {
				item["attributes"] = append(array(item, "attributes"), attribute("custom."+key, val))
				continue
			}
			for _, kind := range metricKinds {
				for _, p := range array(obj(item[kind]), "dataPoints") {
					point := obj(p)
					point["attributes"] = append(array(point, "attributes"), attribute("custom."+key, val))
				}
			}
		}
	}
}
