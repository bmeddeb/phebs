package kafkago

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/extract/sdk"
)

// strictCorpus enforces the worker's streaming contract: every fact must cite
// the most recent Read.
type strictCorpus struct {
	fakeCorpus
	current string
	reads   map[string]int
}

func (c *strictCorpus) Read(ctx context.Context, path string) (sdk.Blob, error) {
	blob, err := c.fakeCorpus.Read(ctx, path)
	if err == nil {
		c.current = path
		c.reads[path]++
	}
	return blob, err
}

func runStrict(t *testing.T, extractor sdk.Extractor, files map[string]string) ([]sdk.Fact, *strictCorpus) {
	t.Helper()
	corpus := &strictCorpus{fakeCorpus: fakeCorpus{files: files}, reads: map[string]int{}}
	var facts []sdk.Fact
	_, err := extractor.Extract(context.Background(), corpus, func(fact sdk.Fact) error {
		if fact.Path != corpus.current {
			return fmt.Errorf("fact cites %s but current read is %s", fact.Path, corpus.current)
		}
		facts = append(facts, fact)
		return nil
	})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	return facts, corpus
}

// rows renders facts as "path predicate object" plus the binding list for
// evidence rows, sorted.
func moduleRows(facts []sdk.Fact) []string {
	var out []string
	for _, fact := range facts {
		row := fact.Path + " " + fact.Assertion.Predicate + " " + fact.Assertion.Object
		if i := strings.Index(fact.Assertion.Detail, `"bindings":`); i >= 0 {
			rest := fact.Assertion.Detail[i+len(`"bindings":`):]
			row += " " + rest[:strings.Index(rest, "]")+1]
		}
		out = append(out, row)
	}
	sort.Strings(out)
	return out
}

func assertModuleRows(t *testing.T, got []sdk.Fact, want ...string) {
	t.Helper()
	gotRows := moduleRows(got)
	sort.Strings(want)
	if strings.Join(gotRows, "\n") != strings.Join(want, "\n") {
		t.Fatalf("rows:\n%s\nwant:\n%s", strings.Join(gotRows, "\n"), strings.Join(want, "\n"))
	}
}

const topicsPackage = `package topics

// Topic is a Kafka topic name.
type Topic = string

const (
	DispatchOfferSent       = "dispatch.offer.sent"
	TripRequested     Topic = "trip.requested"
	unexported              = "never.exported"
	Derived                 = DispatchOfferSent
)

const (
	First = iota
	Second
)

const Spelled string = "payment.settled"

var Mutable = "mutable.topic"
`

func meridianFiles(producer string) map[string]string {
	return map[string]string{
		"go.mod":                       "module example.com/meridian\n\ngo 1.22\n",
		"lib/topics/topics.go":         topicsPackage,
		"lib/topics/topics_test.go":    "package topics\n\nconst DispatchOfferSent = \"test.only\"\n",
		"services/dispatch/produce.go": producer,
	}
}

func TestModuleConstResolvesImportedTopic(t *testing.T) {
	producer := `package dispatch

import (
	"github.com/IBM/sarama"
	"example.com/meridian/lib/topics"
)

func send(p sarama.SyncProducer) {
	p.SendMessage(&sarama.ProducerMessage{Topic: topics.DispatchOfferSent})
	p.SendMessage(&sarama.ProducerMessage{Topic: topics.TripRequested})
	p.SendMessage(&sarama.ProducerMessage{Topic: topics.Spelled})
	p.SendMessage(&sarama.ProducerMessage{Topic: topics.Derived})
	p.SendMessage(&sarama.ProducerMessage{Topic: topics.Second})
	p.SendMessage(&sarama.ProducerMessage{Topic: topics.Mutable})
	p.SendMessage(&sarama.ProducerMessage{Topic: topics.Missing})
}
`
	facts, corpus := runStrict(t, NewProducer(), meridianFiles(producer))
	assertModuleRows(t, facts,
		`services/dispatch/produce.go PRODUCES_TO_TOPIC topic:dispatch.offer.sent ["module-const"]`,
		`services/dispatch/produce.go PRODUCES_TO_TOPIC topic:trip.requested ["module-const"]`,
		`services/dispatch/produce.go PRODUCES_TO_TOPIC topic:payment.settled ["module-const"]`,
		`services/dispatch/produce.go UNRESOLVED_KAFKA_PRODUCER unresolved:selector-expr`,
		`services/dispatch/produce.go UNRESOLVED_KAFKA_PRODUCER unresolved:selector-expr`,
		`services/dispatch/produce.go UNRESOLVED_KAFKA_PRODUCER unresolved:selector-expr`,
		`services/dispatch/produce.go UNRESOLVED_KAFKA_PRODUCER unresolved:selector-expr`,
	)
	if corpus.reads["lib/topics/topics_test.go"] != 1 {
		t.Fatalf("test file of the imported package was read for constants")
	}
	if corpus.reads["go.mod"] != 1 || corpus.reads["lib/topics/topics.go"] != 2 {
		t.Fatalf("reads = %v", corpus.reads)
	}
	for _, fact := range facts {
		if fact.Atom.BlobDigest != "sha256:test-services/dispatch/produce.go" {
			t.Fatalf("fact cites %s", fact.Atom.BlobDigest)
		}
	}
}

func TestModuleConstConsumerPlane(t *testing.T) {
	consumer := `package dispatch

import (
	kafka "github.com/segmentio/kafka-go"
	t "example.com/meridian/lib/topics"
)

func read() *kafka.Reader {
	return kafka.NewReader(kafka.ReaderConfig{Topic: t.TripRequested, GroupID: "dispatch"})
}
`
	facts, _ := runStrict(t, NewConsumer(), meridianFiles(consumer))
	assertModuleRows(t, facts,
		`services/dispatch/produce.go CONSUMES_FROM_TOPIC topic:trip.requested ["module-const"]`,
	)
}

func TestModuleConstRefusals(t *testing.T) {
	cases := map[string]struct {
		files map[string]string
	}{
		"no go.mod in partition": {files: func() map[string]string {
			files := meridianFiles(simpleProducer("example.com/meridian/lib/topics", "topics"))
			delete(files, "go.mod")
			return files
		}()},
		"other module without replace": {files: func() map[string]string {
			files := meridianFiles(simpleProducer("example.com/meridian/lib/topics", "topics"))
			files["lib/go.mod"] = "module example.com/meridian/lib\n"
			return files
		}()},
		"versioned replace": {files: func() map[string]string {
			files := meridianFiles(simpleProducer("example.com/lib/topics", "topics"))
			files["lib/go.mod"] = "module example.com/lib\n"
			files["go.mod"] = "module example.com/meridian\n\nreplace example.com/lib v1.0.0 => ./lib\n"
			return files
		}()},
		"replace target declares another module": {files: func() map[string]string {
			files := meridianFiles(simpleProducer("example.com/lib/topics", "topics"))
			files["lib/go.mod"] = "module example.com/other\n"
			files["go.mod"] = "module example.com/meridian\n\nreplace example.com/lib => ./lib\n"
			return files
		}()},
		"package does not parse": {files: func() map[string]string {
			files := meridianFiles(simpleProducer("example.com/meridian/lib/topics", "topics"))
			files["lib/topics/broken.go"] = "package topics\n\nfunc {\n"
			return files
		}()},
		"package clauses disagree": {files: func() map[string]string {
			files := meridianFiles(simpleProducer("example.com/meridian/lib/topics", "topics"))
			files["lib/topics/gen.go"] = "//go:build ignore\n\npackage main\n"
			return files
		}()},
		"conflicting declarations": {files: func() map[string]string {
			files := meridianFiles(simpleProducer("example.com/meridian/lib/topics", "topics"))
			files["lib/topics/topics_other.go"] = "//go:build other\n\npackage topics\n\nconst DispatchOfferSent = \"dispatch.offer.other\"\n"
			return files
		}()},
		"local variable shadows the import": {files: meridianFiles(`package dispatch

import (
	"github.com/IBM/sarama"
	"example.com/meridian/lib/topics"
)

type cfg struct{ DispatchOfferSent string }

func send(p sarama.SyncProducer) {
	_ = topics.TripRequested
	topics := cfg{}
	p.SendMessage(&sarama.ProducerMessage{Topic: topics.DispatchOfferSent})
}
`)},
		"dot import in the file": {files: meridianFiles(`package dispatch

import (
	. "strings"
	"github.com/IBM/sarama"
	"example.com/meridian/lib/topics"
)

var _ = ToUpper

func send(p sarama.SyncProducer) {
	p.SendMessage(&sarama.ProducerMessage{Topic: topics.DispatchOfferSent})
}
`)},
		"outside package with the same name": {files: meridianFiles(`package dispatch

import (
	"github.com/IBM/sarama"
	"github.com/acme/topics"
)

func send(p sarama.SyncProducer) {
	p.SendMessage(&sarama.ProducerMessage{Topic: topics.DispatchOfferSent})
}
`)},
		"vendored importer": {files: func() map[string]string {
			files := meridianFiles("package x\n")
			files["vendor/acme/send.go"] = simpleProducer("example.com/meridian/lib/topics", "topics")
			delete(files, "services/dispatch/produce.go")
			return files
		}()},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			facts, _ := runStrict(t, NewProducer(), tc.files)
			for _, fact := range facts {
				if fact.Assertion.Predicate == predicateProduces {
					t.Fatalf("resolved %s", fact.Assertion.Object)
				}
				if fact.Assertion.Predicate == predicateUnresolvedProducer &&
					fact.Assertion.Object != "unresolved:selector-expr" {
					t.Fatalf("abstention class %s", fact.Assertion.Object)
				}
			}
			if len(facts) == 0 {
				t.Fatalf("no abstention emitted")
			}
		})
	}
}

func TestModuleConstAcceptsLocalReplaceAndEqualRedeclaration(t *testing.T) {
	files := meridianFiles(simpleProducer("example.com/lib/topics", "topics"))
	files["lib/go.mod"] = "module example.com/lib\n"
	files["go.mod"] = "module example.com/meridian\n\nreplace (\n\texample.com/lib => ./lib // local\n)\n"
	files["lib/topics/topics_linux.go"] = "//go:build linux\n\npackage topics\n\nconst DispatchOfferSent = \"dispatch.offer.sent\"\n"
	facts, _ := runStrict(t, NewProducer(), files)
	assertModuleRows(t, facts,
		`services/dispatch/produce.go PRODUCES_TO_TOPIC topic:dispatch.offer.sent ["module-const"]`,
	)
}

func TestModuleConstNamedImportInNestedModule(t *testing.T) {
	files := map[string]string{
		"go.mod":                   "module example.com/root\n",
		"svc/go.mod":               "module example.com/svc\n",
		"svc/internal/names/n.go":  "package names\n\nconst Orders = \"orders.v2\"\n",
		"svc/cmd/run/main.go":      simpleProducerSelector("example.com/svc/internal/names", "nm", "nm.Orders"),
		"internal/names/shadow.go": "package names\n\nconst Orders = \"wrong.module\"\n",
	}
	facts, _ := runStrict(t, NewProducer(), files)
	assertModuleRows(t, facts,
		`svc/cmd/run/main.go PRODUCES_TO_TOPIC topic:orders.v2 ["module-const"]`,
	)
	// The same import path seen from the root module is outside it.
	files["cmd/main.go"] = simpleProducerSelector("example.com/svc/internal/names", "nm", "nm.Orders")
	facts, _ = runStrict(t, NewProducer(), files)
	assertModuleRows(t, facts,
		`cmd/main.go UNRESOLVED_KAFKA_PRODUCER unresolved:selector-expr`,
		`svc/cmd/run/main.go PRODUCES_TO_TOPIC topic:orders.v2 ["module-const"]`,
	)
}

func TestModuleConstLeavesFilesWithoutSelectorsUnread(t *testing.T) {
	files := meridianFiles(`package dispatch

import "github.com/IBM/sarama"

func send(p sarama.SyncProducer) {
	p.SendMessage(&sarama.ProducerMessage{Topic: "orders"})
}
`)
	_, corpus := runStrict(t, NewProducer(), files)
	if corpus.reads["go.mod"] != 0 || corpus.reads["services/dispatch/produce.go"] != 1 {
		t.Fatalf("reads = %v", corpus.reads)
	}
}

func simpleProducer(importPath, alias string) string {
	return simpleProducerSelector(importPath, "", alias+".DispatchOfferSent")
}

func simpleProducerSelector(importPath, name, selector string) string {
	spec := fmt.Sprintf("%q", importPath)
	if name != "" {
		spec = name + " " + spec
	}
	return fmt.Sprintf(`package dispatch

import (
	"github.com/IBM/sarama"
	%s
)

func send(p sarama.SyncProducer) {
	p.SendMessage(&sarama.ProducerMessage{Topic: %s})
}
`, spec, selector)
}
