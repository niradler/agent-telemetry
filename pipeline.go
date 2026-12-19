package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

type message interface {
	UnmarshalProto([]byte) error
	UnmarshalJSON([]byte) error
	MarshalJSON() ([]byte, error)
	MarshalProto() ([]byte, error)
}

func codec(signal string) message {
	switch signal {
	case "logs":
		return plogotlp.NewExportRequest()
	case "metrics":
		return pmetricotlp.NewExportRequest()
	default:
		return ptraceotlp.NewExportRequest()
	}
}

type object = map[string]any

func array(m object, k string) []any { a, _ := m[k].([]any); return a }
func str(m object, k string) string  { s, _ := m[k].(string); return s }
func obj(v any) object               { m, _ := v.(object); return m }
func decode(signal string, body []byte, isJSON bool) ([]byte, error) {
	m := codec(signal)
	var err error
	if isJSON {
		err = m.UnmarshalJSON(body)
	} else {
		err = m.UnmarshalProto(body)
	}
	if err != nil {
		return nil, err
	}
	return m.MarshalJSON()
}

var safeKeys = strings.Fields("event.name event_name session.id session_id conversation.id model model_name gen_ai.request.model gen_ai.response.model gen_ai.usage.input_tokens gen_ai.usage.output_tokens input_tokens output_tokens cache_read_tokens cache_creation_tokens cost_usd duration_ms ttft_ms success error_class tool_name type status status_code result token_type operation agent.version service.version")

func (c Config) clean(m object) {
	for _, key := range []string{"body", "description", "message", "events", "links", "traceState", "schemaUrl", "exemplars", "metadata", "severityText", "entityRefs", "droppedAttributesCount"} {
		delete(m, key)
	}
	for k, v := range m {
		switch k {
		case "attributes", "filteredAttributes":
			attrs := []any{}
			for _, a := range array(m, k) {
				key := str(obj(a), "key")
				value := obj(obj(a)["value"])
				if secretKey.MatchString(key) || slices.Contains(c.Redact, key) || (!slices.Contains(safeKeys, key) && !slices.Contains(c.Keep, key)) {
					continue
				}
				if len(value) != 1 {
					continue
				}
				for typ, val := range value {
					if slices.Contains([]string{"stringValue", "intValue", "doubleValue", "boolValue"}, typ) && len(str(value, "stringValue")) <= 256 {
						attrs = append(attrs, object{"key": key, "value": object{typ: val}})
					}
				}
			}
			m[k] = attrs
		default:
			switch sub := v.(type) {
			case object:
				c.clean(sub)
			case []any:
				for _, el := range sub {
					if child := obj(el); child != nil {
						c.clean(child)
					}
				}
			}
		}
	}
}
func attribute(key, value string) object {
	return object{"key": key, "value": object{"stringValue": value}}
}
func eventName(item object) string {
	for _, k := range []string{"name", "eventName"} {
		if s := str(item, k); s != "" {
			return s
		}
	}
	for _, v := range array(item, "attributes") {
		k := str(obj(v), "key")
		if k == "event.name" || k == "event_name" {
			return str(obj(obj(v)["value"]), "stringValue")
		}
	}
	return ""
}
func (c Config) process(raw []byte, agent, signal string, d Destination) ([]byte, int, error) {
	c.Redact = append(slices.Clone(c.Redact), d.Redact...)
	var root object
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&root); err != nil {
		return nil, 0, err
	}
	suffix := strings.ToUpper(signal[:1]) + signal[1:]
	records := signal
	if signal == "traces" {
		suffix = "Spans"
		records = "spans"
	} else if signal == "logs" {
		records = "logRecords"
	}
	count := 0
	for _, v := range array(root, "resource"+suffix) {
		group := obj(v)
		resource := object{}
		service := map[string]string{"claude": "claude-code", "codex": "codex", "opencode": "opencode"}[agent]
		attrs := []any{attribute("service.name", service)}
		if c.Device != "" && !slices.Contains(c.Redact, "host.name") {
			attrs = append(attrs, attribute("host.name", c.Device))
		}
		for i, m := range []map[string]string{c.Attributes, d.Attributes} {
			for k, value := range m {
				if _, overridden := d.Attributes[k]; i == 0 && overridden {
					continue
				}
				if !slices.Contains(c.Redact, "custom."+k) {
					attrs = append(attrs, attribute("custom."+k, value))
				}
			}
		}
		resource["attributes"] = attrs
		group["resource"] = resource
		delete(group, "schemaUrl")
		for _, s := range array(group, "scope"+suffix) {
			scope := obj(s)
			delete(scope, "schemaUrl")
			delete(scope, "scope")
			kept := []any{}
			for _, r := range array(scope, records) {
				item := obj(r)
				name := eventName(item)
				if !matches(c.Events, name) || !matches(d.Events, name) {
					continue
				}
				c.clean(item)
				for _, rule := range c.Rules {
					if (rule.Agent == "" || agent == rule.Agent) && (rule.Event == "" || name == rule.Event) {
						for key, val := range rule.Add {
							if slices.Contains(c.Redact, "custom."+key) {
								continue
							}
							if signal == "metrics" {
								for _, kind := range []string{"gauge", "sum", "histogram", "exponentialHistogram", "summary"} {
									for _, p := range array(obj(item[kind]), "dataPoints") {
										point := obj(p)
										point["attributes"] = append(array(point, "attributes"), attribute("custom."+key, val))
									}
								}
							} else {
								item["attributes"] = append(array(item, "attributes"), attribute("custom."+key, val))
							}
						}
					}
				}
				kept = append(kept, item)
				count++
			}
			scope[records] = kept
		}
	}
	if count == 0 {
		return nil, 0, nil
	}
	b, e := json.Marshal(root)
	if e != nil || len(b) > 16<<20 {
		return nil, 0, errors.New("invalid processed batch")
	}
	return b, count, nil
}
