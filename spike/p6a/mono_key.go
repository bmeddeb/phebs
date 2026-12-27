package p6a

import (
	"crypto/sha256"
	"fmt"
	"regexp"
)

// Bucket keys live only in the assignment registry. They are never Git
// names, ACL subjects, revision identities or search result citations.
func monoKey(repo string, index int) string {
	return fmt.Sprintf("p6b/%x/%02d", sha256.Sum256([]byte(repo)), index)
}

var monoKeyPattern = regexp.MustCompile("^p6b/[0-9a-f]{64}/(0[0-9]|1[0-5])$")

func isMonoKey(key string) bool { return monoKeyPattern.MatchString(key) }
