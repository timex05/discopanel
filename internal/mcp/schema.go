package mcp

import (
	"fmt"
	"strings"

	optionsv1 "github.com/discohaus/discopanel/pkg/proto/discopanel/options/v1"
	"github.com/discohaus/discopanel/pkg/protometa"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// MessageSchema builds a draft 2020-12 JSON Schema for a protobuf message descriptor.
// Nested and recursive messages are emitted in $defs to prevent infinite recursion.
func MessageSchema(md protoreflect.MessageDescriptor) map[string]any {
	b := &schemaBuilder{
		root:     md.FullName(),
		defs:     make(map[string]any),
		building: make(map[protoreflect.FullName]bool),
	}
	root := b.buildMessageObject(md)
	if len(b.defs) > 0 {
		root["$defs"] = b.defs
	}
	return root
}

type schemaBuilder struct {
	root     protoreflect.FullName
	defs     map[string]any
	building map[protoreflect.FullName]bool
}

func (b *schemaBuilder) buildMessageObject(md protoreflect.MessageDescriptor) map[string]any {
	fullName := md.FullName()
	b.building[fullName] = true
	defer delete(b.building, fullName)

	props := make(map[string]any, md.Fields().Len())
	fields := md.Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		props[fd.JSONName()] = b.fieldSchema(fd)
	}

	return map[string]any{
		"type":       "object",
		"properties": props,
	}
}

func (b *schemaBuilder) messageRef(md protoreflect.MessageDescriptor) map[string]any {
	switch md.FullName() {
	case "google.protobuf.Timestamp":
		return map[string]any{
			"type":        "string",
			"format":      "date-time",
			"description": "RFC 3339 timestamp",
		}
	case "google.protobuf.Duration":
		return map[string]any{
			"type":        "string",
			"description": "Protobuf duration string (e.g. 30s)",
		}
	case "google.protobuf.Struct":
		return map[string]any{"type": "object"}
	case "google.protobuf.Value":
		return map[string]any{}
	}

	if md.FullName() == b.root {
		return map[string]any{"$ref": "#"}
	}

	key := string(md.FullName())
	if _, exists := b.defs[key]; !exists && !b.building[md.FullName()] {
		// Reserve entry first to handle mutual recursion cleanly.
		b.defs[key] = map[string]any{"type": "object"}
		b.defs[key] = b.buildMessageObject(md)
	}
	return map[string]any{
		"$ref": "#/$defs/" + key,
	}
}

func (b *schemaBuilder) fieldSchema(fd protoreflect.FieldDescriptor) map[string]any {
	var schema map[string]any
	switch {
	case fd.IsMap():
		valSchema := b.scalarOrMessageSchema(fd.MapValue())
		schema = map[string]any{
			"type":                 "object",
			"additionalProperties": valSchema,
		}
	case fd.IsList():
		schema = map[string]any{
			"type":  "array",
			"items": b.scalarOrMessageSchema(fd),
		}
	default:
		schema = b.scalarOrMessageSchema(fd)
	}

	if desc := fieldDescription(fd); desc != "" {
		if existing, ok := schema["description"].(string); ok && existing != "" {
			schema["description"] = desc + " (" + existing + ")"
		} else {
			schema["description"] = desc
		}
	}

	return schema
}

func (b *schemaBuilder) scalarOrMessageSchema(fd protoreflect.FieldDescriptor) map[string]any {
	switch fd.Kind() {
	case protoreflect.BoolKind:
		return map[string]any{"type": "boolean"}
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return map[string]any{"type": "integer"}
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind,
		protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return map[string]any{
			"type":        []string{"integer", "string"},
			"description": "64-bit integer (number or decimal string)",
		}
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return map[string]any{"type": "number"}
	case protoreflect.StringKind:
		return map[string]any{"type": "string"}
	case protoreflect.BytesKind:
		return map[string]any{
			"type":        "string",
			"format":      "byte",
			"description": "Base64-encoded binary content",
		}
	case protoreflect.EnumKind:
		return enumSchema(fd.Enum())
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return b.messageRef(fd.Message())
	default:
		return map[string]any{}
	}
}

func enumSchema(ed protoreflect.EnumDescriptor) map[string]any {
	vals := ed.Values()
	names := make([]string, 0, vals.Len())
	for i := range vals.Len() {
		names = append(names, string(vals.Get(i).Name()))
	}
	schema := map[string]any{
		"type": "string",
		"enum": names,
	}
	if et, ok := proto.GetExtension(ed.Options(), optionsv1.E_EnumType).(*optionsv1.EnumType); ok && et != nil && et.Label != "" {
		schema["description"] = et.Label
	}
	return schema
}

func fieldDescription(fd protoreflect.FieldDescriptor) string {
	ext, ok := proto.GetExtension(fd.Options(), optionsv1.E_Prop).(*optionsv1.PropField)
	if !ok || ext == nil {
		return ""
	}
	var parts []string
	if ext.Label != "" {
		parts = append(parts, ext.Label)
	}
	if ext.Desc != "" {
		parts = append(parts, ext.Desc)
	}
	if ext.DefaultValue != "" {
		parts = append(parts, fmt.Sprintf("default: %s", ext.DefaultValue))
	}
	if len(ext.Options) > 0 {
		parts = append(parts, fmt.Sprintf("options: %s", strings.Join(ext.Options, ", ")))
	}
	// Reference protometa to keep package metadata behavior aligned with schema annotations.
	_ = protometa.Props
	return strings.Join(parts, ". ")
}
