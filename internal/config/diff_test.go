package config

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func mustParse(t *testing.T, in string) *Config {
	t.Helper()
	cfg, err := Parse([]byte(in))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	return cfg
}

const diffOrgBlock = `
connections:
  - name: org
    type: github
    token: tok-one
    orgs: [acme, beta]
  - name: infra
    type: git
    url: /srv/git/infra.git
    watch: true
`

const diffRevisionsBlock = `
revisions:
  git.example.com/team/api:
    release-1: refs/heads/release/1
    v1.4.0: refs/tags/v1.4.0
`

const diffBase = diffOrgBlock + diffRevisionsBlock

const diffRevisionsOnly = `
revisions:
  git.example.com/team/api:
    release-1: refs/heads/release/1
    v1.4.0: refs/tags/v1.4.0
`

func TestDiff(t *testing.T) {
	tests := []struct {
		name   string
		before string
		after  string
		want   Changes
		pre    func(*testing.T)
	}{
		{
			name:   "identical",
			before: diffBase,
			after:  diffBase,
			want:   Changes{},
		},
		{
			name:   "comments and whitespace only",
			before: diffBase,
			after: `
# the connection list is rotated quarterly

connections:
  - name: org
    type: github
    token: tok-one
    orgs: [acme, beta]

  - name: infra
    type: git
    url: /srv/git/infra.git
    watch: true

revisions:
  git.example.com/team/api:
    release-1: refs/heads/release/1
    v1.4.0: refs/tags/v1.4.0
`,
			want: Changes{},
		},
		{
			name:   "connection precedence changes with the list order",
			before: diffBase,
			after: `
connections:
  - name: infra
    type: git
    url: /srv/git/infra.git
    watch: true
  - name: org
    type: github
    token: tok-one
    orgs: [acme, beta]
revisions:
  git.example.com/team/api:
    release-1: refs/heads/release/1
    v1.4.0: refs/tags/v1.4.0
`,
			want: Changes{ConnectionOrder: []string{"infra", "org"}},
		},
		{
			name: "overlapping owners swap claiming credentials",
			before: `
connections:
  - name: primary
    type: github
    token: primary-token
    orgs: [acme]
  - name: secondary
    type: github
    token: secondary-token
    orgs: [acme]
`,
			after: `
connections:
  - name: secondary
    type: github
    token: secondary-token
    orgs: [acme]
  - name: primary
    type: github
    token: primary-token
    orgs: [acme]
`,
			want: Changes{ConnectionOrder: []string{"secondary", "primary"}},
		},
		{
			name:   "membership order carries no meaning",
			before: diffBase,
			after: `
connections:
  - name: org
    type: github
    token: tok-one
    orgs: [beta, acme]
  - name: infra
    type: git
    url: /srv/git/infra.git
    watch: true
` + diffRevisionsBlock,
			want: Changes{},
		},
		{
			name: "expanded env token unchanged",
			before: `
connections:
  - name: org
    type: github
    token: ${PHEBS_TEST_DIFF_TOKEN}
    orgs: [acme]
`,
			after: `
connections:
  - name: org
    type: github
    token: ${PHEBS_TEST_DIFF_TOKEN}
    orgs: [acme]
`,
			pre:  func(t *testing.T) { t.Setenv("PHEBS_TEST_DIFF_TOKEN", "resolved-value") },
			want: Changes{},
		},
		{
			name:   "added connection",
			before: diffBase,
			after: `
connections:
  - name: org
    type: github
    token: tok-one
    orgs: [acme, beta]
  - name: infra
    type: git
    url: /srv/git/infra.git
    watch: true
  - name: extra
    type: github
    token: tok-two
    users: [octo]
` + diffRevisionsBlock,
			want: Changes{Connections: []ConnectionChange{
				{Name: "extra", Kind: ChangeAdded},
			}},
		},
		{
			name:   "removed connection",
			before: diffBase,
			after: `
connections:
  - name: org
    type: github
    token: tok-one
    orgs: [acme, beta]
` + diffRevisionsBlock,
			want: Changes{Connections: []ConnectionChange{
				{Name: "infra", Kind: ChangeRemoved},
			}},
		},
		{
			name:   "rotated token",
			before: diffBase,
			after: `
connections:
  - name: org
    type: github
    token: tok-two
    orgs: [acme, beta]
  - name: infra
    type: git
    url: /srv/git/infra.git
    watch: true
` + diffRevisionsBlock,
			want: Changes{Connections: []ConnectionChange{
				{Name: "org", Kind: ChangeModified, Fields: []string{"token"}},
			}},
		},
		{
			name:   "watch toggled",
			before: diffBase,
			after: `
connections:
  - name: org
    type: github
    token: tok-one
    orgs: [acme, beta]
  - name: infra
    type: git
    url: /srv/git/infra.git
` + diffRevisionsBlock,
			want: Changes{Connections: []ConnectionChange{
				{Name: "infra", Kind: ChangeModified, Fields: []string{"watch"}},
			}},
		},
		{
			name:   "url changed",
			before: diffBase,
			after: `
connections:
  - name: org
    type: github
    token: tok-one
    orgs: [acme, beta]
  - name: infra
    type: git
    url: /srv/git/other.git
    watch: true
` + diffRevisionsBlock,
			want: Changes{Connections: []ConnectionChange{
				{Name: "infra", Kind: ChangeModified, Fields: []string{"url"}},
			}},
		},
		{
			name:   "type change with its required fields",
			before: diffBase,
			after: `
connections:
  - name: org
    type: github
    token: tok-one
    orgs: [acme, beta]
  - name: infra
    type: gitea
    url: https://git.example.com
    orgs: [acme]
` + diffRevisionsBlock,
			want: Changes{Connections: []ConnectionChange{
				{Name: "infra", Kind: ChangeModified, Fields: []string{"orgs", "type", "url", "watch"}},
			}},
		},
		{
			name: "http_auth added",
			before: `
connections:
  - name: mirror
    type: git
    url: https://git.example.com/infra.git
`,
			after: `
connections:
  - name: mirror
    type: git
    url: https://git.example.com/infra.git
    http_auth:
      username: deploy
      password: pw-one
`,
			want: Changes{Connections: []ConnectionChange{
				{Name: "mirror", Kind: ChangeModified, Fields: []string{"http_auth"}},
			}},
		},
		{
			name: "http_auth password rotated",
			before: `
connections:
  - name: mirror
    type: git
    url: https://git.example.com/infra.git
    http_auth:
      username: deploy
      password: pw-one
`,
			after: `
connections:
  - name: mirror
    type: git
    url: https://git.example.com/infra.git
    http_auth:
      username: deploy
      password: pw-two
`,
			want: Changes{Connections: []ConnectionChange{
				{Name: "mirror", Kind: ChangeModified, Fields: []string{"http_auth"}},
			}},
		},
		{
			name:   "exclude changed",
			before: diffBase,
			after: `
connections:
  - name: org
    type: github
    token: tok-one
    orgs: [acme, beta]
    exclude:
      archived: true
  - name: infra
    type: git
    url: /srv/git/infra.git
    watch: true
` + diffRevisionsBlock,
			want: Changes{Connections: []ConnectionChange{
				{Name: "org", Kind: ChangeModified, Fields: []string{"exclude"}},
			}},
		},
		{
			name: "app block rotated",
			before: `
connections:
  - name: org
    type: github
    token: tok-one
    orgs: [acme]
`,
			after: `
connections:
  - name: org
    type: github
    orgs: [acme]
    app:
      id: 42
      installation_id: 7
      private_key: fake-pem-bytes
`,
			want: Changes{Connections: []ConnectionChange{
				{Name: "org", Kind: ChangeModified, Fields: []string{"app", "token"}},
			}},
		},
		{
			name:   "added removed and modified together",
			before: diffBase,
			after: `
connections:
  - name: org
    type: github
    token: tok-two
    orgs: [acme, beta]
  - name: extra
    type: github
    token: tok-three
    users: [octo]
` + diffRevisionsBlock,
			want: Changes{Connections: []ConnectionChange{
				{Name: "extra", Kind: ChangeAdded},
				{Name: "infra", Kind: ChangeRemoved},
				{Name: "org", Kind: ChangeModified, Fields: []string{"token"}},
			}},
		},
		{
			name:   "revision repository added",
			before: diffRevisionsOnly,
			after: `
revisions:
  git.example.com/team/api:
    release-1: refs/heads/release/1
    v1.4.0: refs/tags/v1.4.0
  git.example.com/team/web:
    main: refs/heads/main
`,
			want: Changes{Revisions: []RevisionChange{
				{Repo: "git.example.com/team/web", Kind: ChangeAdded},
			}},
		},
		{
			name:   "revision repository removed",
			before: diffRevisionsOnly,
			after: `
revisions:
  git.example.com/team/web:
    main: refs/heads/main
`,
			want: Changes{Revisions: []RevisionChange{
				{Repo: "git.example.com/team/api", Kind: ChangeRemoved},
				{Repo: "git.example.com/team/web", Kind: ChangeAdded},
			}},
		},
		{
			name:   "empty revisions map versus absent block",
			before: "revisions: {}\n",
			after:  "{}\n",
			want:   Changes{},
		},
		{
			name:   "revision selector added",
			before: diffRevisionsOnly,
			after: `
revisions:
  git.example.com/team/api:
    release-1: refs/heads/release/1
    v1.4.0: refs/tags/v1.4.0
    v1.5.0: refs/tags/v1.5.0
`,
			want: Changes{Revisions: []RevisionChange{
				{Repo: "git.example.com/team/api", Kind: ChangeModified,
					Added: []string{"v1.5.0"}},
			}},
		},
		{
			name:   "revision selector removed",
			before: diffRevisionsOnly,
			after: `
revisions:
  git.example.com/team/api:
    release-1: refs/heads/release/1
`,
			want: Changes{Revisions: []RevisionChange{
				{Repo: "git.example.com/team/api", Kind: ChangeModified,
					Removed: []string{"v1.4.0"}},
			}},
		},
		{
			name:   "revision ref changed",
			before: diffRevisionsOnly,
			after: `
revisions:
  git.example.com/team/api:
    release-1: refs/heads/release/2
    v1.4.0: refs/tags/v1.4.0
`,
			want: Changes{Revisions: []RevisionChange{
				{Repo: "git.example.com/team/api", Kind: ChangeModified,
					Changed: []string{"release-1"}},
			}},
		},
		{
			name:   "revision mixed",
			before: diffRevisionsOnly,
			after: `
revisions:
  git.example.com/team/api:
    release-1: refs/heads/release/2
    v1.5.0: refs/tags/v1.5.0
`,
			want: Changes{Revisions: []RevisionChange{
				{Repo: "git.example.com/team/api", Kind: ChangeModified,
					Added:   []string{"v1.5.0"},
					Removed: []string{"v1.4.0"},
					Changed: []string{"release-1"}},
			}},
		},
		{
			name:   "server section changed",
			before: diffBase,
			after: `
server:
  addr: 127.0.0.1:3071
` + diffOrgBlock + diffRevisionsBlock,
			want: Changes{Restart: []string{"server"}},
		},
		{
			name:   "auth section changed",
			before: diffBase,
			after: `
auth:
  api_key: key-one
` + diffOrgBlock + diffRevisionsBlock,
			want: Changes{Restart: []string{"auth"}},
		},
		{
			name:   "permissions block presence requires restart",
			before: diffBase,
			after:  diffBase + "\npermissions: {}\n",
			want:   Changes{Restart: []string{"permissions"}},
		},
		{
			name:   "contexts changed",
			before: diffBase,
			after: `
contexts:
  core:
    - github.com/acme/*
` + diffOrgBlock + diffRevisionsBlock,
			want: Changes{Restart: []string{"contexts"}},
		},
		{
			name:   "explicit default in sync requires restart",
			before: diffBase,
			after: `
sync:
  poll_interval: 15s
` + diffOrgBlock + diffRevisionsBlock,
			want: Changes{Restart: []string{"sync"}},
		},
		{
			name:   "multiple restart sections in table order",
			before: diffBase,
			after: `
server:
  addr: 127.0.0.1:3071
permissions: {}
` + diffOrgBlock + diffRevisionsBlock,
			want: Changes{Restart: []string{"permissions", "server"}},
		},
		{
			name:   "restart reason does not hide connection changes",
			before: diffBase,
			after: `
auth:
  api_key: key-one
connections:
  - name: org
    type: github
    token: tok-two
    orgs: [acme, beta]
  - name: infra
    type: git
    url: /srv/git/infra.git
    watch: true
` + diffRevisionsBlock,
			want: Changes{
				Connections: []ConnectionChange{
					{Name: "org", Kind: ChangeModified, Fields: []string{"token"}},
				},
				Restart: []string{"auth"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.pre != nil {
				tt.pre(t)
			}
			before := mustParse(t, tt.before)
			after := mustParse(t, tt.after)
			got := Diff(before, after)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Diff() =\n  got:  %s\n  want: %s", got, tt.want)
			}
			if got.Empty() != tt.want.Empty() {
				t.Errorf("Empty() = %v, want %v", got.Empty(), tt.want.Empty())
			}
		})
	}
}

func TestDiffCoversEveryConfigSection(t *testing.T) {
	classified := map[string]bool{"connections": true, "revisions": true}
	for _, section := range restartSections {
		if classified[section.name] {
			t.Fatalf("restartSections lists %q twice", section.name)
		}
		classified[section.name] = true
	}
	typ := reflect.TypeOf(Config{})
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		tag := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if tag == "" || tag == "-" {
			t.Errorf("Config field %s has no usable yaml tag; classify it for reload", field.Name)
			continue
		}
		if !classified[tag] {
			t.Errorf("Config field %s (yaml %q) is not classified: a restart-bound section must be listed in restartSections", field.Name, tag)
		}
	}
}

func TestChangesStringOmitsSecrets(t *testing.T) {
	before := mustParse(t, `
connections:
  - name: org
    type: github
    token: first-secret
    orgs: [acme]
`)
	after := mustParse(t, `
connections:
  - name: org
    type: github
    token: second-secret
    orgs: [acme]
`)
	changes := Diff(before, after)
	if changes.Empty() {
		t.Fatal("Diff() reported no changes for a rotated token")
	}
	got := changes.String()
	for _, secret := range []string{"first-secret", "second-secret"} {
		if strings.Contains(got, secret) {
			t.Errorf("String() = %q, want it to omit the secret value", got)
		}
	}
	if !strings.Contains(got, "modified org [token]") {
		t.Errorf("String() = %q, want the name-and-field form", got)
	}
}

func TestChangesStringRendersConnectionOrder(t *testing.T) {
	before := mustParse(t, `
connections:
  - name: primary
    type: github
    token: primary-token
    orgs: [acme]
  - name: secondary
    type: github
    token: secondary-token
    orgs: [acme]
`)
	after := mustParse(t, `
connections:
  - name: secondary
    type: github
    token: secondary-token
    orgs: [acme]
  - name: primary
    type: github
    token: primary-token
    orgs: [acme]
`)
	changes := Diff(before, after)
	if changes.Empty() {
		t.Fatal("Diff() reported no changes for a precedence swap")
	}
	if got := changes.String(); !strings.Contains(got, "connections order: secondary, primary") {
		t.Errorf("String() = %q, want the precedence line", got)
	}
}

func TestDiffOfCommittedConfigsIsEmpty(t *testing.T) {
	for _, path := range []string{
		"../../docs/config.example.yaml",
		"../../phebs-kafka-demo.yaml",
		"../../phebs-otel-demo.yaml",
		"../../phebs-thrift-demo.yaml",
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		cfg, err := Parse(raw)
		if err != nil {
			t.Fatalf("Parse(%s) error = %v", path, err)
		}
		if changes := Diff(cfg, cfg); !changes.Empty() {
			t.Errorf("Diff(%s, itself) = %q, want empty", path, changes)
		}
	}
}
