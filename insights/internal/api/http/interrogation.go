package http

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/odigos-io/odigos/insights/internal/api/http/apimap"
	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

const interrogationCallTreesMaxLimit = 1000

// listInterrogationCallTrees is the GET /api/v1/interrogation/call-trees handler.
func (a *API) listInterrogationCallTrees(c *gin.Context) {
	var params apitypes.ListInterrogationCallTreesParams
	if err := c.ShouldBindQuery(&params); err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	out, err := a.ListInterrogationCallTrees(c.Request.Context(), params)
	if err != nil {
		if errors.Is(err, errInvalidCallTreeParams) {
			writeError(c, http.StatusBadRequest, err)
			return
		}
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

var errInvalidCallTreeParams = errors.New("invalid call tree parameters")

// ListInterrogationCallTrees returns a workload container's transactions with their
// call trees.
func (a *API) ListInterrogationCallTrees(ctx context.Context, params apitypes.ListInterrogationCallTreesParams) (apitypes.InterrogationCallTreeList, error) {
	listParams := repo.CallTreeTransactionsParams{
		Namespace:      strings.TrimSpace(params.Namespace),
		WorkloadKind:   strings.TrimSpace(params.WorkloadKind),
		WorkloadName:   strings.TrimSpace(params.WorkloadName),
		ContainerName:  strings.TrimSpace(params.ContainerName),
		TransactionIDs: params.TransactionId,
		Search:         strings.TrimSpace(params.Search),
		Limit:          params.Limit,
		Offset:         params.Offset,
	}
	if listParams.Namespace == "" || listParams.WorkloadKind == "" || listParams.WorkloadName == "" || listParams.ContainerName == "" {
		return apitypes.InterrogationCallTreeList{}, errors.Join(errInvalidCallTreeParams, errors.New("namespace, workload_kind, workload_name and container_name are required"))
	}
	if listParams.Limit < 0 || listParams.Limit > interrogationCallTreesMaxLimit || listParams.Offset < 0 {
		return apitypes.InterrogationCallTreeList{}, errors.Join(errInvalidCallTreeParams, errors.New("limit must be 1-1000 and offset must not be negative"))
	}
	txs, err := a.Repo.ListCallTreeTransactions(ctx, listParams)
	if err != nil {
		return apitypes.InterrogationCallTreeList{}, err
	}
	return apimap.InterrogationCallTreeList(txs), nil
}
