import { gql } from '@apollo/client';

// The interrogations API (Insights), in the shapes the kit's interrogation pages read.

const SOURCE = `
  namespace
  kind
  name
`;

const TRIGGER = `
  kind
  actor
`;

const REASONS = `
  text
  basis
  changeIds
  transactionIds
`;

const INTERROGATION_FIELDS = `
  id
  displayId
  title
  source { ${SOURCE} }
  goal
  question
  transactionIds
  allowChanges
  budget { maxProbes timeLimitSeconds maxRounds }
  trigger { ${TRIGGER} }
  status
  endReason
  error
  createdAt
  startedAt
  deadlineAt
  extendedSeconds
  endedAt
  stop { requestedAt changes actor }
  scope { transactionId operation kind selectedBy }
  progress { round maxRounds node wait { reason since deadlineAt } }
  certainty
  changeCounts { total live reverting reverted expired failed denied nextExpiryAt }
  usage { rounds durationSeconds probesUsed maxProbes modelCalls inputTokens outputTokens model }
  lastSequence
`;

const READING = `
  transactions
  functions
  edges
  newEdges
`;

const INTERROGATION_DETAIL_FIELDS = `
  ${INTERROGATION_FIELDS}
  answer { text summary reasons { ${REASONS} } certainty final round updatedAt }
  rounds {
    round
    state
    outcome
    final
    startedAt
    endedAt
    nodes { name state visits enteredAt leftAt }
    observed { ${READING} }
    reply { text summary reasons { ${REASONS} } certainty done }
    proposed
    applied
    observedAfter { ${READING} }
    timings { transactionId windowSeconds requests errors avgMs p95Ms maxMs avgSpans uncoveredAvgMs }
  }
  changes {
    id
    measured { windowSeconds measuredAt spans errors avgMs p95Ms maxMs selfAvgMs topErrors { message count } }
  }
`;

export const INTERROGATION_CHANGE_FIELDS = `
  id
  interrogationId
  interrogation { id displayId title status round trigger { ${TRIGGER} } }
  source { ${SOURCE} }
  round
  target
  probe { language className methodName packageName functionName receiverName receiverMethodName signature }
  state
  lifetime
  reason
  category
  checks
  denyReason
  blockReason
  actions
  proposedAt
  appliedAt
  expiresAt
  keptAt
  keptBy
  endedAt
  endReason
`;

const CHANGES_SUMMARY_FIELDS = `
  live
  temporary
  permanent
  byKind { kind live }
  nextExpiryAt
  nextExpiryChangeId
  bySource { source { ${SOURCE} } language live probes maxProbes }
`;

const BUDGET_OPTION = `
  supported
  default
  min
  max
  choices
`;

export const GET_INTERROGATIONS = gql`
  query GetInterrogations($limit: Int, $before: String) {
    insights {
      interrogations(limit: $limit, before: $before) { ${INTERROGATION_FIELDS} }
    }
  }
`;

export const GET_INTERROGATION = gql`
  query GetInterrogation($id: String!) {
    insights {
      interrogation(id: $id) { ${INTERROGATION_DETAIL_FIELDS} }
    }
  }
`;

export const GET_INTERROGATION_RUN_CHANGES = gql`
  query GetInterrogationRunChanges($id: String!) {
    insights {
      interrogationRunChanges(id: $id) { ${INTERROGATION_CHANGE_FIELDS} }
    }
  }
`;

export const GET_INTERROGATION_SUMMARY = gql`
  query GetInterrogationSummary {
    insights {
      interrogationSummary {
        queued
        running
        runningSources { ${SOURCE} }
        total
        concluded
        avgRounds
        avgDurationSeconds
        changes { ${CHANGES_SUMMARY_FIELDS} }
        modelUsage { calls inputTokens outputTokens model gateway }
      }
    }
  }
`;

export const GET_INTERROGATION_OPTIONS = gql`
  query GetInterrogationOptions {
    insights {
      interrogationOptions {
        enabled
        modelConfigured
        goals { value supported default }
        cases { id goal question }
        changeKinds { value supported default }
        scopeBy { value defaultWithCase defaultWithQuestion }
        budget {
          maxProbes { ${BUDGET_OPTION} }
          maxAddedSpansPerMin { ${BUDGET_OPTION} }
          timeLimitSeconds { ${BUDGET_OPTION} }
        }
        maxRounds
        extend { defaultSeconds maxTotalSeconds }
        maxOpen
        maxTransactionIds
      }
    }
  }
`;

export const GET_INTERROGATION_CHANGES = gql`
  query GetInterrogationChanges($limit: Int) {
    insights {
      interrogationChanges(limit: $limit) { ${INTERROGATION_CHANGE_FIELDS} }
    }
  }
`;

export const GET_INTERROGATION_CHANGES_SUMMARY = gql`
  query GetInterrogationChangesSummary {
    insights {
      interrogationChangesSummary { ${CHANGES_SUMMARY_FIELDS} }
    }
  }
`;
