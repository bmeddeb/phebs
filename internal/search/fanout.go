package search

import (
	"context"
	"reflect"

	"github.com/bmeddeb/phebs/internal/servicequery"
	"github.com/bmeddeb/phebs/internal/store"
)

// ResolveScope validates a distributed request before any dispatch. Use
// the same parser as a single reader, including quoted revision syntax.
func ResolveScope(ctx context.Context, st store.Store, selector ScopeSelector, raw string) (ScopeSelector, string, error) {
	selector, err := validateScopeSelector(selector)
	if err != nil {
		return ScopeSelector{}, "", err
	}
	_, rev, err := compileQuery(ctx, st, nil, raw)
	if rev == "" {
		rev = "HEAD"
	}
	return selector, rev, err
}

// AllCodeReceipt binds only the citations that survived the global limit.
// It cannot establish that every required repository answered.
func AllCodeReceipt(raw string, result *Result) (ScopeReceipt, error) {
	return newScopeReceipt(ScopeSelector{Kind: ScopeAllCode}, raw, result, nil)
}

// ValidServiceReceipt checks the single-owner result against the exact
// request and emitted citations before a coordinator forwards it.
func ValidServiceReceipt(scope ScopeSelector, raw string, result *Result) bool {
	if result == nil || result.Scope == nil || result.Scope.Authority == nil || scope.Kind != ScopeService {
		return false
	}
	expected, err := newScopeReceipt(scope, raw, result, result.Scope.Authority)
	return err == nil && reflect.DeepEqual(expected, *result.Scope)
}

// PartitionServiceReceipt seals a completed P6B service result. Direct
// readers and cursor validation continue to require the direct topology.
func PartitionServiceReceipt(s ScopeSelector, raw string, r *Result, a servicequery.Authority) (ScopeReceipt, error) {
	if s.Kind != ScopeService || s.Repository != a.Repository || s.ServiceKey != a.ServiceKey || servicequery.ValidatePartitionAuthority(a) != nil {
		return ScopeReceipt{}, ErrInvalidScopeSelector
	}
	return newScopeReceipt(s, raw, r, &a)
}
