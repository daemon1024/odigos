package postgres

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/odigos-io/odigos/insights/internal/repo"
)

func (r *Repo) UpsertSourceVersions(ctx context.Context, versions []repo.SourceVersion) error {
	if len(versions) == 0 {
		return nil
	}
	// Key order, so concurrent replicas lock the rows in the same order.
	sorted := append([]repo.SourceVersion(nil), versions...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].SourceID != sorted[j].SourceID {
			return sorted[i].SourceID < sorted[j].SourceID
		}
		return sorted[i].Tag < sorted[j].Tag
	})
	rows := make([][]any, 0, len(sorted))
	for _, v := range sorted {
		rows = append(rows, []any{v.SourceID, v.Tag, v.FirstSeen, v.LastSeen})
	}
	err := r.inTx(ctx, func(tx pgx.Tx) error {
		// The source row rides the transactions flush; skipping a version whose
		// source is gone (an inventory reset) keeps one row from failing the batch.
		return execBatch(ctx, tx,
			`INSERT INTO source_versions (source_id, tag, first_seen, last_seen)
			 SELECT $1::bigint, $2::text, $3::timestamptz, $4::timestamptz
			 WHERE EXISTS (SELECT 1 FROM sources WHERE source_id = $1::bigint)
			 ON CONFLICT (source_id, tag) DO UPDATE SET
				first_seen = LEAST(source_versions.first_seen, EXCLUDED.first_seen),
				last_seen = GREATEST(source_versions.last_seen, EXCLUDED.last_seen)`,
			rows)
	})
	if err != nil {
		return fmt.Errorf("upsert source versions: %w", err)
	}
	return nil
}

func (r *Repo) ListSourceVersions(ctx context.Context) ([]repo.SourceVersion, error) {
	return queryRows(ctx, r.pool, "list source versions",
		`SELECT source_id, tag, first_seen, last_seen FROM source_versions`,
		func(s rowScanner) (repo.SourceVersion, error) {
			var v repo.SourceVersion
			err := s.Scan(&v.SourceID, &v.Tag, &v.FirstSeen, &v.LastSeen)
			return v, err
		})
}

func (r *Repo) ListServiceVersions(ctx context.Context, namespace, service string) ([]repo.ServiceVersion, error) {
	return queryRows(ctx, r.pool, "list service versions",
		`SELECT v.source_id, v.tag, v.first_seen, v.last_seen, COALESCE(c.container_name, '')
		 FROM source_versions AS v
		 LEFT JOIN k8s_source_identity AS c ON c.source_id = v.source_id
		 WHERE v.source_id IN (
			SELECT t.source_id FROM `+transactionsWithNamespace+`
			WHERE t.service = $1 AND `+transactionNamespace+` = $2)
		 ORDER BY v.first_seen DESC, v.tag ASC`,
		func(s rowScanner) (repo.ServiceVersion, error) {
			var v repo.ServiceVersion
			err := s.Scan(&v.SourceID, &v.Tag, &v.FirstSeen, &v.LastSeen, &v.ContainerName)
			return v, err
		},
		service, namespace)
}

// An anomaly is always its own source's change; a violation can be another
// source's (a new caller).
// pending is a change that still needs a decision: open, and hidden inside the
// release because it is held for review or an attack.
var upgradeCausedFindings = `SELECT t.source_id, a.caused_by_tag AS tag, a.max_score, a.last_seen, a.held_for_review,
		` + pendingExpr("a") + ` AS pending
	FROM anomaly_issues AS a JOIN transactions AS t ON t.transaction_id = a.transaction_id
	WHERE a.caused_by_tag <> '' AND a.release_relation = ''
	UNION ALL
	SELECT g.caused_by_source_id, g.caused_by_tag, g.max_score, g.last_seen, g.held_for_review,
		` + pendingExpr("g") + `
	FROM guardrail_violations AS g
	WHERE g.caused_by_tag <> '' AND g.release_relation = ''`

func pendingExpr(alias string) string {
	return fmt.Sprintf(`(%[1]s.held_for_review OR %[1]s.in_release) AND NOT (%[2]s) AND NOT (%[3]s)`, alias, terminalExpr(alias), dismissedExpr(alias))
}

// ListUpgrades matches every namespace or service when that argument is empty.
// Only k8s sources carry an image tag.
func (r *Repo) ListUpgrades(ctx context.Context, namespace, service string) ([]repo.Upgrade, error) {
	upgrades, err := queryRows(ctx, r.pool, "list upgrades",
		`SELECT v.source_id, v.tag, v.first_seen, v.last_seen, k.namespace, s.service, k.container_name,
			count(c.tag), COALESCE(max(c.max_score), 0), COALESCE(max(c.last_seen), 'epoch'),
			count(c.tag) FILTER (WHERE c.held_for_review AND c.pending AND v.review_decision <> '`+string(repo.UpgradeRejected)+`'),
			count(c.tag) FILTER (WHERE c.pending AND v.review_decision <> '`+string(repo.UpgradeRejected)+`'), v.review_decision, v.reviewed_at
		 FROM source_versions AS v
		 JOIN k8s_source_identity AS k ON k.source_id = v.source_id
		 JOIN LATERAL (SELECT min(service) AS service FROM transactions WHERE source_id = v.source_id) AS s ON TRUE
		 LEFT JOIN (`+upgradeCausedFindings+`) AS c ON c.source_id = v.source_id AND c.tag = v.tag
		 WHERE s.service IS NOT NULL AND ($1 = '' OR k.namespace = $1) AND ($2 = '' OR s.service = $2)
		 GROUP BY v.source_id, v.tag, k.namespace, s.service, k.container_name, v.review_decision, v.reviewed_at
		 ORDER BY v.source_id, v.first_seen`,
		func(s rowScanner) (repo.Upgrade, error) {
			var u repo.Upgrade
			err := s.Scan(&u.SourceID, &u.Tag, &u.FirstSeen, &u.LastSeen, &u.Namespace, &u.Service, &u.ContainerName,
				&u.Changes, &u.MaxScore, &u.LastChangeAt, &u.Held, &u.Pending, &u.ReviewDecision, &u.ReviewedAt)
			return u, err
		},
		namespace, service)
	if err != nil {
		return nil, err
	}
	for i := 1; i < len(upgrades); i++ {
		if upgrades[i].SourceID == upgrades[i-1].SourceID {
			upgrades[i].PreviousTag = upgrades[i-1].Tag
		}
	}
	slices.SortStableFunc(upgrades, func(a, b repo.Upgrade) int { return b.FirstSeen.Compare(a.FirstSeen) })
	return upgrades, nil
}

func (r *Repo) ListUpgradeChanges(ctx context.Context, namespace, service, tag string) ([]repo.AnomalyIssue, error) {
	return queryRows(ctx, r.pool, "list upgrade changes",
		`SELECT `+anomalyIssueCols+`
		 FROM anomaly_issues AS a
		 JOIN transactions AS t ON t.transaction_id = a.transaction_id
		 `+namespaceJoin+`
		 WHERE k.namespace = $1 AND t.service = $2 AND a.caused_by_tag = $3
		 ORDER BY a.max_score DESC, a.last_seen DESC`,
		scanAnomalyIssue, namespace, service, tag)
}

// ListUpgradeViolations includes the violations the upgrade caused in other
// services.
func (r *Repo) ListUpgradeViolations(ctx context.Context, namespace, service, tag string) ([]repo.GuardrailViolationGroup, error) {
	return queryRows(ctx, r.pool, "list upgrade violations",
		`SELECT `+guardrailViolationCols+`, COALESCE((
			SELECT t.operation FROM trace_observations AS o
			JOIN transactions AS t ON t.transaction_id = o.transaction_id
			WHERE o.sample_reason = 'guardrail:' || g.rule_key || ':' || g.offending AND t.service = split_part(g.scope_key, '/', 2)
			ORDER BY o.observed_at DESC LIMIT 1), '')
		 FROM guardrail_violations AS g
		 WHERE g.caused_by_tag = $3 AND g.caused_by_source_id IN (
			SELECT t.source_id FROM `+transactionsWithNamespace+` WHERE k.namespace = $1 AND t.service = $2)
		 ORDER BY g.max_score DESC, g.last_seen DESC`,
		func(s rowScanner) (repo.GuardrailViolationGroup, error) {
			var operation string
			g, err := scanGuardrailViolationGroup(withExtra{s, []any{&operation}})
			g.Operation = operation
			return g, err
		}, namespace, service, tag)
}

// withExtra scans columns a query selects after a shared scanner's.
type withExtra struct {
	rowScanner
	extra []any
}

func (s withExtra) Scan(dest ...any) error { return s.rowScanner.Scan(append(dest, s.extra...)...) }

func (r *Repo) SetUpgradeReviewDecision(ctx context.Context, namespace, service, tag string, decision repo.UpgradeReviewDecision) error {
	if _, err := r.pool.Exec(ctx,
		`UPDATE source_versions SET review_decision = $4, reviewed_at = now()
		 WHERE tag = $3 AND source_id IN (
			SELECT t.source_id FROM `+transactionsWithNamespace+` WHERE k.namespace = $1 AND t.service = $2)`,
		namespace, service, tag, string(decision)); err != nil {
		return fmt.Errorf("set upgrade review decision %s/%s %s: %w", namespace, service, tag, err)
	}
	return nil
}

func (r *Repo) pruneSourceVersions(ctx context.Context) (int64, error) {
	tag, err := r.pool.Exec(ctx,
		`DELETE FROM source_versions AS v
		 USING (
			SELECT source_id, tag,
				row_number() OVER (PARTITION BY source_id ORDER BY first_seen DESC, tag DESC) AS rank
			FROM source_versions
		 ) AS ranked
		 WHERE ranked.rank > $1 AND v.source_id = ranked.source_id AND v.tag = ranked.tag`,
		repo.MaxVersionsPerSource)
	if err != nil {
		return 0, fmt.Errorf("prune source versions: %w", err)
	}
	return tag.RowsAffected(), nil
}
