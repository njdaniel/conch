// The approval object of pkg/schema/approval.go, option.go and state.go,
// generated into generated.ts. A message carries one as the data of a payload
// of schema approvalPayloadSchema.
export { castDecisionRequestV1, listApprovalsResponseV1, type CastDecisionRequestV1, type ListApprovalsResponseV1 } from './generated';
// One approval by id, with its resolution once terminal (issue #2688).
export { approvalResolutionV1, decision, getApprovalResponseV1, outcome, type ApprovalResolutionV1, type Decision, type GetApprovalResponseV1, type Outcome } from './generated';
export { approvalState, approvalV1, approvalV1PayloadSchema as approvalPayloadSchema, escalationTarget, option, type ApprovalState, type ApprovalV1, type EscalationTarget, type EscalationTargetKind, type NtfyTopicEscalationTarget, type Option, type OptionKind, type PrincipalEscalationTarget } from './generated';
