package http

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/odigos-io/odigos/insights/internal/api/http/apimap"
	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/engine"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// blastRadiusDefaultDepth is how many hops out the subgraph expands in each
// direction when the caller omits ?depth.
const blastRadiusDefaultDepth = 2

// blastRadiusMaxDepth bounds the requested depth; the store also caps the total
// node count, but a small depth ceiling keeps a single query from fanning out.
const blastRadiusMaxDepth = 5

// listServices is the GET /api/v1/services handler; it returns per-(namespace,
// service) rollups, most active first, for the group-by-service overview.
func (a *API) listServices(c *gin.Context) {
	services, err := a.Repo.ListServiceStats(c.Request.Context(), 1000)
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	limit := a.LiveSystemSettings().MaxTransactionsPerService
	c.JSON(http.StatusOK, apimap.ServiceStatList(services, limit))
}

// listServiceNames is the GET /api/v1/service-names handler; it returns every
// distinct service name Insights has seen, for guardrail caller/callee pickers.
func (a *API) listServiceNames(c *gin.Context) {
	names, err := a.Repo.ListServiceNames(c.Request.Context())
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, apimap.ServiceNameList(names))
}

// getServiceProfile is the GET /api/v1/services/profile handler; it returns
// observed callers/callees/egress/transactions for one service so Guardrails
// can seed allowlists from live traffic.
func (a *API) getServiceProfile(c *gin.Context) {
	service := strings.TrimSpace(c.Query("service"))
	if service == "" {
		writeError(c, http.StatusBadRequest, errors.New("missing service"))
		return
	}
	namespace := strings.TrimSpace(c.Query("namespace"))

	profile, err := a.Repo.GetServiceProfile(c.Request.Context(), namespace, service)
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, apimap.FromServiceProfile(profile))
}

func (a *API) listServiceVersions(c *gin.Context) {
	namespace := strings.TrimSpace(c.Query("namespace"))
	service := strings.TrimSpace(c.Query("service"))
	if namespace == "" || service == "" {
		writeError(c, http.StatusBadRequest, errors.New("missing namespace or service"))
		return
	}
	versions, err := a.Repo.ListServiceVersions(c.Request.Context(), namespace, service)
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, apimap.ServiceVersionList(versions))
}

func (a *API) listUpgrades(c *gin.Context) {
	upgrades, err := a.Repo.ListUpgrades(c.Request.Context(), strings.TrimSpace(c.Query("namespace")), strings.TrimSpace(c.Query("service")))
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, apimap.UpgradeList(upgrades))
}

func (a *API) getUpgrade(c *gin.Context) {
	namespace := strings.TrimSpace(c.Query("namespace"))
	service := strings.TrimSpace(c.Query("service"))
	version := strings.TrimSpace(c.Query("version"))
	if namespace == "" || service == "" || version == "" {
		writeError(c, http.StatusBadRequest, errors.New("missing namespace, service or version"))
		return
	}
	ctx := c.Request.Context()
	upgrades, err := a.Repo.ListUpgrades(ctx, namespace, service)
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	i := slices.IndexFunc(upgrades, func(u repo.Upgrade) bool { return u.Tag == version })
	if i < 0 {
		writeError(c, http.StatusNotFound, errors.New("release not found"))
		return
	}
	anomalies, err := a.Repo.ListUpgradeChanges(ctx, namespace, service, version)
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	violations, err := a.Repo.ListUpgradeViolations(ctx, namespace, service, version)
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	behaviors := map[string]apimap.ServiceBehavior{}
	var lookupErr error
	known := func(svc string) apimap.ServiceBehavior {
		if b, ok := behaviors[svc]; ok {
			return b
		}
		b, err := a.serviceBehavior(ctx, namespace, svc)
		lookupErr = cmp.Or(lookupErr, err)
		behaviors[svc] = b
		return b
	}
	libraryCalls := func(issue repo.AnomalyIssue) map[string][]string {
		calls, err := a.libraryCalls(ctx, issue, service)
		lookupErr = cmp.Or(lookupErr, err)
		return calls
	}
	detail := apimap.FromUpgradeDetail(upgrades[i], anomalies, violations, known, libraryCalls)
	if lookupErr != nil {
		writeError(c, http.StatusInternalServerError, lookupErr)
		return
	}
	for j := range detail.ReleaseChanges {
		if detail.ReleaseChanges[j].Kind != apitypes.FileAccess {
			continue
		}
		files, err := a.openedFiles(ctx, anomalies, service)
		if err != nil {
			writeError(c, http.StatusInternalServerError, err)
			return
		}
		detail.ReleaseChanges[j].Files = files
	}
	// File access is only worth showing with the files it opened.
	detail.ReleaseChanges = slices.DeleteFunc(detail.ReleaseChanges, func(change apitypes.ReleaseChange) bool {
		return change.Kind == apitypes.FileAccess && len(change.Files) == 0
	})
	c.JSON(http.StatusOK, detail)
}

// releaseFilesLimit bounds the paths a release detail lists.
const releaseFilesLimit = 20

// openedFiles lists the paths the release's sample traces opened, so its file
// access says which files. It reads one stored sample per finding that opened
// files.
func (a *API) openedFiles(ctx context.Context, anomalies []repo.AnomalyIssue, service string) ([]string, error) {
	var files []string
	seen := map[string]bool{}
	for _, issue := range anomalies {
		if len(files) >= releaseFilesLimit {
			break
		}
		if !strings.Contains(string(issue.Evidence), "syscall openat") {
			continue
		}
		samples, err := a.Repo.ListObservationsWithRaw(ctx, issue.TransactionID, repo.AnomalySampleReason(issue.Signature), 1)
		if err != nil {
			return files, err
		}
		for _, sample := range samples {
			for _, span := range engine.SpansFromOTLP(sample.RawOTLP) {
				if span.Service != service || !strings.HasPrefix(span.Name, "syscall openat") {
					continue
				}
				for _, attr := range span.Attrs {
					if attr.Key == "file.path" && attr.Value != "" && !seen[attr.Value] && len(files) < releaseFilesLimit {
						seen[attr.Value] = true
						files = append(files, attr.Value)
					}
				}
			}
		}
	}
	return files, nil
}

// libraryCalls reads one stored sample of the finding for apimap.LibraryCalls.
func (a *API) libraryCalls(ctx context.Context, issue repo.AnomalyIssue, service string) (map[string][]string, error) {
	calls := map[string][]string{}
	samples, err := a.Repo.ListObservationsWithRaw(ctx, issue.TransactionID, repo.AnomalySampleReason(issue.Signature), 1)
	if err != nil {
		return calls, err
	}
	for _, sample := range samples {
		maps.Copy(calls, apimap.LibraryCalls(engine.SpansFromOTLP(sample.RawOTLP), service))
	}
	return calls, nil
}

// releaseBehaviorLimit bounds how many of a called service's transactions a
// release detail reads.
const releaseBehaviorLimit = 200

// serviceBehavior is everything a service's own baselines already hold, so a
// release that starts calling it is not charged with it.
func (a *API) serviceBehavior(ctx context.Context, namespace, service string) (apimap.ServiceBehavior, error) {
	b := apimap.ServiceBehavior{Operations: map[string]bool{}, Responses: map[string][]string{}, Edges: map[string]bool{}, Peers: map[string]bool{}, Libraries: map[string]bool{}, Sites: map[string]bool{}, Queries: map[string]bool{}}
	stats, err := a.Repo.ListTransactionStats(ctx, repo.TransactionListParams{Namespace: namespace, Service: service, Limit: releaseBehaviorLimit})
	if err != nil {
		return b, err
	}
	for _, st := range stats {
		apimap.AddTransactionBehavior(&b, st.Transaction.Operation)
		classes, err := a.Repo.GetBaselineForTransaction(ctx, st.Transaction.ID)
		if err != nil {
			return b, err
		}
		for _, class := range classes {
			apimap.AddBaselineBehavior(&b, class)
		}
	}
	return b, nil
}

func (a *API) acceptUpgrade(c *gin.Context) { a.reviewUpgrade(c, repo.UpgradeAccepted) }

func (a *API) rejectUpgrade(c *gin.Context) { a.reviewUpgrade(c, repo.UpgradeRejected) }

func (a *API) reviewUpgrade(c *gin.Context, decision repo.UpgradeReviewDecision) {
	if _, ok := a.requireAdmin(c); !ok {
		return
	}
	var ref apitypes.UpgradeRef
	if err := c.ShouldBindJSON(&ref); err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	if ref.Namespace == "" || ref.Service == "" || ref.Version == "" {
		writeError(c, http.StatusBadRequest, errors.New("missing namespace, service or version"))
		return
	}
	held, err := a.ReviewUpgrade(c.Request.Context(), ref.Namespace, ref.Service, ref.Version, decision)
	if err != nil {
		writeAPIError(c, err)
		return
	}
	c.JSON(http.StatusOK, apitypes.UpgradeReviewResult{Decision: apitypes.UpgradeReviewDecision(decision), Findings: held})
}

// getServiceBlastRadius is the GET /api/v1/services/blast-radius handler; it
// returns the service-graph neighborhood (callers/callees plus virtual
// dependencies) around one service for the per-anomaly blast-radius map.
func (a *API) getServiceBlastRadius(c *gin.Context) {
	service := strings.TrimSpace(c.Query("service"))
	if service == "" {
		writeError(c, http.StatusBadRequest, errors.New("missing service"))
		return
	}
	namespace := strings.TrimSpace(c.Query("namespace"))

	depth := blastRadiusDefaultDepth
	if raw := strings.TrimSpace(c.Query("depth")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeError(c, http.StatusBadRequest, errors.New("depth must be a positive integer"))
			return
		}
		if n > blastRadiusMaxDepth {
			n = blastRadiusMaxDepth
		}
		depth = n
	}

	sub, err := a.Repo.QueryBlastRadius(c.Request.Context(), namespace, service, depth)
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, apimap.FromBlastRadiusSubgraph(sub))
}
