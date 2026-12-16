package store

// Both adapters recompute identities and aggregate counts using the same
// immutable descriptors. A control repair can retain the semantic digest.
const MaxCallerGenerationPairs = maxCallerGenerationPairs

func (g CallerGenerationIdentity) Prepare() (CallerGenerationIdentity, error) {
	return prepareCallerGeneration(g)
}
func (p CallerLeafPair) Prepare(g CallerGenerationIdentity) (CallerLeafPair, error) {
	return prepareCallerLeafPair(g, p)
}
func (o CallerLeafOutcome) Prepare() (CallerLeafOutcome, error) { return prepareCallerLeafOutcome(o) }
func (o CallerLeafOutcome) ValidateStored() error {
	_, err := validatePersistedCallerLeafOutcome(callerLeafOutcomeRec{CallerLeafOutcome: o, Repository: o.Generation.Repository, GenerationDigest: o.Generation.Digest, Domain: o.Pair.Domain, LeafPrefix: o.Pair.LeafPrefix})
	return err
}

func (a CallerGenerationAdmission) Prepare(pairs []CallerLeafPair, outcomes []CallerLeafOutcome) (CallerGenerationAdmission, error) {
	input := CallerGenerationAdmission{Generation: a.Generation, Disposition: a.Disposition, PeakOpenFiles: a.PeakOpenFiles}
	result, _, err := prepareCallerGenerationAdmission(input, pairs, outcomes)
	return result, err
}
func (a CallerGenerationAdmission) ValidateStored() error {
	_, err := validatePersistedCallerGenerationAdmission(callerGenerationAdmissionRec{CallerGenerationAdmission: a, Repository: a.Generation.Repository, GenerationDigest: a.Generation.Digest})
	return err
}

func (p CallerGenerationPublication) Prepare(a CallerGenerationAdmission, outcomes []CallerLeafOutcome) (CallerGenerationPublication, error) {
	result, _, err := prepareCallerGenerationPublication(p, a, outcomes)
	return result, err
}
func (p CallerGenerationPublication) ValidateStored() error {
	_, err := validateCallerGenerationPublication(callerGenerationPublicationRec{CallerGenerationPublication: p, Repository: p.Generation.Repository, GenerationDigest: p.Generation.Digest})
	return err
}

func (p CallerGenerationPublication) Summary() CallerGenerationPublicationSummary {
	return CallerGenerationPublicationSummary{Generation: p.Generation, Upstream: p.Upstream, PairPayloadDigest: p.PairPayloadDigest, PairSetDigest: p.PairSetDigest,
		PairCount: p.PairCount, ArtifactCount: p.ArtifactCount, ResultCount: p.ResultCount, AbstentionCount: p.AbstentionCount,
		CoverageRecordCount: p.CoverageRecordCount, CoveredCandidateCount: p.CoveredCandidateCount, CanonicalBytes: p.CanonicalBytes,
		StagingBytes: p.StagingBytes, PeakOpenFiles: p.PeakOpenFiles, ManifestDigest: p.ManifestDigest, ManifestPath: p.ManifestPath,
		PublicationRevision: p.PublicationRevision, PublicationIncarnation: p.PublicationIncarnation, WriterSchema: p.WriterSchema, PublishedAt: p.PublishedAt}
}

func (p CallerGenerationPublicationSummary) ValidateStored() error {
	id := callerGenerationPublicationID(p.Generation.Repository)
	_, err := validateCallerGenerationPublicationSummary(callerGenerationPublicationSummaryRec{CallerGenerationPublicationSummary: p, Repository: p.Generation.Repository, GenerationDigest: p.Generation.Digest, RecID: &id})
	return err
}

func ValidCallerGenerationDigest(digest string) bool { return validSHA256Digest(digest) }
