package config

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestConfigExampleDocumentsEveryOption(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "config.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Parse(data); err != nil {
		t.Fatalf("config example is not loadable: %v", err)
	}

	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}

	want := make(map[string]bool)
	collectSchemaPaths(reflect.TypeFor[Config](), "", want)

	documented := make(map[string]bool)
	var active []configExampleEvent
	collectActiveConfigPaths(&document, reflect.TypeFor[Config](), "", documented, &active)
	collectCommentedConfigPaths(data, reflect.TypeFor[Config](), active, documented)

	var missing []string
	for path := range want {
		if !documented[path] {
			missing = append(missing, path)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("docs/config.example.yaml does not document these YAML options:\n  %s", strings.Join(missing, "\n  "))
	}
}

// TestOIDCDeprecatedFlagAloneKeepsOIDCDisabled pins that the deprecated
// allow_insecure_http does not count toward IsZero: a v0.3.28 config whose
// oidc block holds only `allow_insecure_http: false` still leaves OIDC off
// instead of demanding issuer, client and redirect.
func TestOIDCDeprecatedFlagAloneKeepsOIDCDisabled(t *testing.T) {
	cfg, err := Parse([]byte("auth:\n  oidc: {allow_insecure_http: false}\n"))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if !cfg.Auth.OIDC.IsZero() {
		t.Fatalf("oidc = %+v, want disabled", cfg.Auth.OIDC)
	}
}

// TestConfigurationGuideOIDCSnippetsParse joins the guide's OpenID Connect
// block with the access-token block that extends it and parses the result,
// so the two snippets cannot drift apart or contradict validation: the
// PHEBS-74 snippet listed client_id as a bearer audience, which the
// validator refuses.
func TestConfigurationGuideOIDCSnippetsParse(t *testing.T) {
	// The guide spells the client secret as a documented ${ENV} reference.
	t.Setenv("PHEBS_OIDC_CLIENT_SECRET", "guide-snippet")
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "guides", "CONFIGURATION.md"))
	if err != nil {
		t.Fatal(err)
	}
	merged := guideMergeOIDCBlocks(t,
		guideYAMLBlock(t, data, "#### OpenID Connect"),
		guideYAMLBlock(t, data, "#### OIDC access tokens for MCP clients"))
	cfg, err := Parse(merged)
	if err != nil {
		t.Fatalf("guide snippets do not parse together: %v\n%s", err, merged)
	}
	if !cfg.Auth.OIDC.AcceptBearerTokens || len(cfg.Auth.OIDC.BearerAudiences) == 0 {
		t.Fatalf("access-token snippet did not reach the config: oidc = %+v", cfg.Auth.OIDC)
	}
}

// guideYAMLBlock returns the first fenced yaml block after the heading.
func guideYAMLBlock(t *testing.T, doc []byte, heading string) []byte {
	t.Helper()
	text := string(doc)
	i := strings.Index(text, heading)
	if i < 0 {
		t.Fatalf("heading %q not found", heading)
	}
	rest := text[i:]
	start := strings.Index(rest, "```yaml\n")
	if start < 0 {
		t.Fatalf("no yaml block after %q", heading)
	}
	rest = rest[start+len("```yaml\n"):]
	end := strings.Index(rest, "```")
	if end < 0 {
		t.Fatalf("unterminated yaml block after %q", heading)
	}
	return []byte(rest[:end])
}

// guideMergeOIDCBlocks layers the second snippet's auth.oidc keys over the
// first, as the guide presents the second as an extension of the first.
func guideMergeOIDCBlocks(t *testing.T, base, extra []byte) []byte {
	t.Helper()
	var b, e map[string]any
	if err := yaml.Unmarshal(base, &b); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(extra, &e); err != nil {
		t.Fatal(err)
	}
	boidc, ok := b["auth"].(map[string]any)["oidc"].(map[string]any)
	if !ok {
		t.Fatal("base snippet has no auth.oidc mapping")
	}
	eoidc, ok := e["auth"].(map[string]any)["oidc"].(map[string]any)
	if !ok {
		t.Fatal("extension snippet has no auth.oidc mapping")
	}
	for key, value := range eoidc {
		boidc[key] = value
	}
	merged, err := yaml.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return merged
}

func TestOpenTelemetryDemoConfigIsPortableAndEnablesContractAtlas(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "phebs-otel-demo.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "/Users/") {
		t.Fatal("OpenTelemetry demo config contains a machine-specific home path")
	}

	cfg, err := Parse(data)
	if err != nil {
		t.Fatalf("OpenTelemetry demo config is not loadable: %v", err)
	}
	if !cfg.Experimental.ProvisionalProtoExtraction {
		t.Fatal("OpenTelemetry demo config must explicitly enable provisional contract extraction")
	}
	if len(cfg.Connections) != 1 ||
		cfg.Connections[0].URL != "https://github.com/open-telemetry/opentelemetry-demo.git" {
		t.Fatalf("OpenTelemetry demo connection = %#v", cfg.Connections)
	}
	if !filepath.IsAbs(cfg.Server.DataDir) ||
		filepath.Base(cfg.Server.DataDir) != ".phebs-otel-demo" {
		t.Fatalf("OpenTelemetry demo data_dir = %q, want portable user-local path", cfg.Server.DataDir)
	}
}

func TestThriftDemoConfigIsPortableAndEnablesBothPacks(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "phebs-thrift-demo.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "/Users/") {
		t.Fatal("Thrift demo config contains a machine-specific home path")
	}

	cfg, err := Parse(data)
	if err != nil {
		t.Fatalf("Thrift demo config is not loadable: %v", err)
	}
	if !cfg.Experimental.ProvisionalThriftExtraction || !cfg.Experimental.ProvisionalProtoExtraction {
		t.Fatal("Thrift demo config must explicitly enable both provisional packs")
	}
	urls := make([]string, 0, len(cfg.Connections))
	for _, connection := range cfg.Connections {
		urls = append(urls, connection.URL)
	}
	sort.Strings(urls)
	want := []string{
		"https://github.com/jaegertracing/jaeger-client-go.git",
		"https://github.com/jaegertracing/jaeger-idl.git",
		"https://github.com/jaegertracing/jaeger.git",
	}
	if !reflect.DeepEqual(urls, want) {
		t.Fatalf("Thrift demo connections = %v", urls)
	}
	if !filepath.IsAbs(cfg.Server.DataDir) ||
		filepath.Base(cfg.Server.DataDir) != ".phebs-thrift-demo" {
		t.Fatalf("Thrift demo data_dir = %q, want portable user-local path", cfg.Server.DataDir)
	}
}

func TestKafkaDemoConfigIsPortableAndEnablesTheKafkaPack(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "phebs-kafka-demo.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "/Users/") {
		t.Fatal("Kafka demo config contains a machine-specific home path")
	}

	cfg, err := Parse(data)
	if err != nil {
		t.Fatalf("Kafka demo config is not loadable: %v", err)
	}
	if !cfg.Experimental.ProvisionalKafkaExtraction {
		t.Fatal("Kafka demo config must explicitly enable the provisional kafka pack")
	}
	if cfg.Experimental.ProvisionalProtoExtraction || cfg.Experimental.ProvisionalThriftExtraction {
		t.Fatal("Kafka demo config stays focused: the other provisional packs remain off")
	}
	urls := make([]string, 0, len(cfg.Connections))
	for _, connection := range cfg.Connections {
		urls = append(urls, connection.URL)
	}
	sort.Strings(urls)
	want := []string{
		"https://github.com/IBM/sarama.git",
		"https://github.com/segmentio/kafka-go.git",
	}
	if !reflect.DeepEqual(urls, want) {
		t.Fatalf("Kafka demo connections = %v", urls)
	}
	if !filepath.IsAbs(cfg.Server.DataDir) ||
		filepath.Base(cfg.Server.DataDir) != ".phebs-kafka-demo" {
		t.Fatalf("Kafka demo data_dir = %q, want portable user-local path", cfg.Server.DataDir)
	}
}

type configExampleEvent struct {
	line   int
	indent int
	path   string
	typ    reflect.Type
	key    string // non-empty only for a commented mapping key
}

func collectSchemaPaths(typ reflect.Type, prefix string, paths map[string]bool) {
	typ = dereferenceConfigType(typ)
	switch typ.Kind() {
	case reflect.Struct:
		for _, field := range yamlConfigFields(typ) {
			path := joinConfigPath(prefix, yamlConfigFieldName(field))
			paths[path] = true
			collectSchemaPaths(field.Type, path, paths)
		}
	case reflect.Slice, reflect.Array:
		collectSchemaPaths(typ.Elem(), prefix, paths)
	case reflect.Map:
		collectSchemaPaths(typ.Elem(), prefix+".*", paths)
	}
}

func collectActiveConfigPaths(node *yaml.Node, typ reflect.Type, prefix string, paths map[string]bool, events *[]configExampleEvent) {
	for node.Kind == yaml.DocumentNode || node.Kind == yaml.AliasNode {
		if node.Kind == yaml.DocumentNode {
			if len(node.Content) == 0 {
				return
			}
			node = node.Content[0]
		} else {
			node = node.Alias
		}
	}

	typ = dereferenceConfigType(typ)
	switch typ.Kind() {
	case reflect.Struct:
		if node.Kind != yaml.MappingNode {
			return
		}
		fields := make(map[string]reflect.StructField)
		for _, field := range yamlConfigFields(typ) {
			fields[yamlConfigFieldName(field)] = field
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			field, ok := fields[key.Value]
			if !ok {
				continue
			}
			path := joinConfigPath(prefix, key.Value)
			paths[path] = true
			*events = append(*events, configExampleEvent{
				line: key.Line, indent: key.Column - 1, path: path, typ: field.Type,
			})
			collectActiveConfigPaths(value, field.Type, path, paths, events)
		}
	case reflect.Slice, reflect.Array:
		if node.Kind != yaml.SequenceNode {
			return
		}
		for _, child := range node.Content {
			collectActiveConfigPaths(child, typ.Elem(), prefix, paths, events)
		}
	case reflect.Map:
		if node.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			path := prefix + ".*"
			*events = append(*events, configExampleEvent{
				line: key.Line, indent: key.Column - 1, path: path, typ: typ.Elem(),
			})
			collectActiveConfigPaths(value, typ.Elem(), path, paths, events)
		}
	}
}

func collectCommentedConfigPaths(data []byte, root reflect.Type, active []configExampleEvent, paths map[string]bool) {
	events := append([]configExampleEvent(nil), active...)
	for lineNumber, line := range strings.Split(string(data), "\n") {
		indent, key, ok := commentedYAMLKey(line)
		if ok {
			events = append(events, configExampleEvent{
				line: lineNumber + 1, indent: indent, key: key,
			})
		}
	}
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].line != events[j].line {
			return events[i].line < events[j].line
		}
		return events[i].indent < events[j].indent
	})

	stack := []configExampleEvent{{indent: -1, typ: root}}
	for _, event := range events {
		for len(stack) > 1 && stack[len(stack)-1].indent >= event.indent {
			stack = stack[:len(stack)-1]
		}
		if event.key == "" {
			stack = append(stack, event)
			continue
		}

		parent := stack[len(stack)-1]
		parentType := dereferenceConfigType(parent.typ)
		if parentType.Kind() == reflect.Map {
			stack = append(stack, configExampleEvent{
				indent: event.indent, path: parent.path + ".*", typ: parentType.Elem(),
			})
			continue
		}
		for _, field := range yamlConfigFields(parentType) {
			if yamlConfigFieldName(field) != event.key {
				continue
			}
			path := joinConfigPath(parent.path, event.key)
			paths[path] = true
			stack = append(stack, configExampleEvent{
				indent: event.indent, path: path, typ: field.Type,
			})
			break
		}
	}
}

// commentedYAMLKey accepts only comment-only lines whose content is a single
// YAML mapping entry, optionally as a sequence item. One space after '#' is formatting; further spaces retain
// the example's nesting relative to the comment marker.
func commentedYAMLKey(line string) (int, string, bool) {
	leading := len(line) - len(strings.TrimLeft(line, " "))
	rest := line[leading:]
	if !strings.HasPrefix(rest, "# ") {
		return 0, "", false
	}
	content := strings.TrimPrefix(rest, "# ")
	nested := len(content) - len(strings.TrimLeft(content, " "))
	content = strings.TrimSpace(content)
	// A sequence item "- key: value" documents the item's first field at the
	// column after the dash, where its sibling fields sit.
	if item, ok := strings.CutPrefix(content, "- "); ok {
		content, nested = item, nested+2
	}

	var node yaml.Node
	if err := yaml.Unmarshal([]byte(content), &node); err != nil || len(node.Content) != 1 {
		return 0, "", false
	}
	root := node.Content[0]
	if root.Kind != yaml.MappingNode || len(root.Content) != 2 || root.Content[0].Kind != yaml.ScalarNode {
		return 0, "", false
	}
	return leading + nested, root.Content[0].Value, true
}

func yamlConfigFields(typ reflect.Type) []reflect.StructField {
	typ = dereferenceConfigType(typ)
	for typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
		typ = dereferenceConfigType(typ.Elem())
	}
	if typ.Kind() != reflect.Struct {
		return nil
	}
	fields := make([]reflect.StructField, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		name := yamlConfigFieldName(field)
		if field.IsExported() && name != "" && name != "-" {
			fields = append(fields, field)
		}
	}
	return fields
}

func yamlConfigFieldName(field reflect.StructField) string {
	name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
	return name
}

func dereferenceConfigType(typ reflect.Type) reflect.Type {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	return typ
}

func joinConfigPath(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}
