package postgres

import (
	"context"
	"fmt"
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
