package http

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/odigos-io/odigos/insights/internal/api/http/apimap"
	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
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
		writeError(c, http.StatusNotFound, errors.New("upgrade not found"))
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
	c.JSON(http.StatusOK, apimap.FromUpgradeDetail(upgrades[i], anomalies, violations))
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
