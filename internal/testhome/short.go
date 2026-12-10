package testhome

// shortSkips names, per module-relative package directory, the tests that
// `go test -short` (make test-fast) leaves out. Full runs — make test, check,
// ci, ci-darwin, ci-linux, test-linux and the pre-push hook — never pass
// -short and run every test.
//
// The list is chosen by measurement, not by kind: for each package whose
// serial test time exceeded a 240s budget, its slowest tests in that run, until
// the remainder fit. Packages run in parallel, so the largest remainder sets
// the wall-clock time of the fast tier. Measured with go test -json ./... on a
// loaded macOS host (load average about 75) on 2026-12-09; tests in packages
// under the budget, including every conformance gate, stay in the fast tier.
// TestShortSkipsNameRealTests fails when an entry stops naming a test.
var shortSkips = map[string][]string{
	"internal/app": {
		"TestApplyAndAutoReportPartiallyChangedNativeRemoval",
		"TestApplyRepeatsActivityAndClaimsAfterSalvageIO",
		"TestApplyRepeatsDeliveryAfterRemoteRevert",
		"TestAutomaticLoopReceiptAlwaysCapturesReadyThresholds",
		"TestCleanupGoalAdmissionCadenceAndSLO",
		"TestConfigStatesCommandExitAndNoMutation",
		"TestDoctorRelaysASubsystemWarning",
		"TestDoctorReportsAnUnhealthySubsystemAndPointsAtIt",
		"TestDoctorReportsIgnoredAdmissionCounts",
		"TestDoctorUnhealthyEnrolledSourceDoesNotExitSuccess",
		"TestFinalCredentialAfterPatchSalvageIsSticky",
		"TestFinalIgnoredGateRepeatsAfterAdmission",
		"TestIgnoredAdmissionLetsSafeSmallerPassByteBound",
		"TestIgnoredAdmissionReReadsCandidateAndPrimaryEveryRun",
		"TestIgnoredDisposalAutoCountsAndArchive",
		"TestIgnoredSalvageAutoWithoutPrimaryCopyWaiver",
		"TestJudgeBackoffStateProblemsStillPublishHost",
		"TestJudgeCapsRotatesAndDoesNotHoldApplyLock",
		"TestJudgeCarriesFreshReclaimAndDefersTreesTooYoungToUseAVerdict",
		"TestJudgeCountsOnlyActuallyPublishedAndCarriedRows",
		"TestJudgeRateLimitBackoffKeepsPublishingHostVerdicts",
		"TestJudgeReportsDocumentWriteFailureWithoutClaimingPublication",
		"TestJudgeRetriesTransientFailureNextRunAndReportsCooldown",
		"TestJudgedRootUnitRequiresCapabilityAndExactNativeRegistration",
		"TestJudgmentDirtyApplyPreservesGitAdministration",
		"TestJudgmentDoctorFindings",
		"TestJudgmentDoctorNamesMissingAdapter",
		"TestLiveJudgedCompletionUnknownCommitReachesSalvageAge",
		"TestMissingIgnoredAdmissionReaderIsVisibleAndFailClosed",
		"TestPatchAdmissionCombinedBoundDiffersFromRawSnapshot",
		"TestPatchCaptureAdmissionDoesNotStarveSafeSmallerCandidate",
		"TestRecoveryArtifactMarkerRefusesPlannedCompaction",
		"TestRecoveryCompactVerdictAndDispatch",
		"TestRecoveryCompactionAppliedEndToEnd",
		"TestRecoveryCompactionDisposableIgnoredPlansAndRemovesTree",
		"TestRecoveryCompactionWarningBoundsAndTooNew",
		"TestRecoveryCompactionWithoutReview",
		"TestRecoveryStripAppliedOutcomePreservesItsGateReason",
		"TestRecoveryTargetsStripWithoutAnswerAndReclaimOnlyWhenAuthorized",
		"TestScopedAutoPublishesOnlyItsOwnReceipt",
		"TestSixtyFourDayDeliveredArtifactTreeFreesDisk",
		"TestSixtyFourDayDetachedArtifactTreeReclaimsActivePathSafely",
		"TestStorageActivityReadsAdmissionWithoutMutation",
		"TestStorageApplyBudgetsBeforeAndAfterActions",
		"TestStorageApplyGatesWholeCandidateRegardlessOfEntryOrder",
		"TestStorageApplyRotatesTheJournalForANewPlan",
		"TestStorageApplyWholePlanRefusalsNeverReachRemove",
		"TestStorageAutoDeletesDeliveredButRetainsUnregisteredAndClaimedUnits",
		"TestStorageAutoEstimatedMeasurementsMatchSchemaAndDiscloseSummaryBasis",
		"TestStorageAutoMakesBoundedProgressAcrossTruncatedPlans",
		"TestStorageAutoNoEligibleClasses",
		"TestStorageAutoRecordsAlreadyRunningSkipWithoutCreatingExecutionReceipt",
		"TestStoragePreviewReportsDecisionsAndReasons",
		"TestV2HostFixturesParseAndEvaluate",
	},
	"internal/storage/darwinapfs": {
		"TestApplySafetyIgnoredAllowlistAndCredentialGates",
		"TestIgnoredScratchSalvage",
	},
	// Not slow: listed so that a -short run proves the skip took effect.
	"internal/testhome": {
		"TestShortSkipsTakeEffect",
	},
	"internal/vcs": {
		"TestDeliveredRemovalReleasesOnlyRegenerableSubmodules",
		"TestExactMergedPRRemovalAndRefusal",
	},
}
