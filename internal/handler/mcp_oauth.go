package handler

import (
	"context"
	stderrors "errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jrmatherly/ai-kb/internal/agent/approval"
	"github.com/jrmatherly/ai-kb/internal/errors"
	"github.com/jrmatherly/ai-kb/internal/logger"
	"github.com/jrmatherly/ai-kb/internal/mcp"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	secutils "github.com/jrmatherly/ai-kb/internal/utils"
)

// oauthConnectionCleanupTimeout bounds reading the OAuth client registration
// when the callback recycles cached connections.
const oauthConnectionCleanupTimeout = 5 * time.Second

// MCPOAuthHandler exposes the per-user MCP OAuth2 authorization-code flow:
// kicking off authorization (discovery + dynamic client registration + PKCE),
// receiving the provider redirect, reporting authorization status, and
// revoking a user's token.
type MCPOAuthHandler struct {
	oauth      *mcp.OAuthManager
	mcpManager *mcp.MCPManager
	svc        interfaces.MCPServiceService
	gate       *approval.Gate
}

// NewMCPOAuthHandler constructs the handler.
func NewMCPOAuthHandler(
	oauth *mcp.OAuthManager,
	mcpManager *mcp.MCPManager,
	svc interfaces.MCPServiceService,
	gate *approval.Gate,
) *MCPOAuthHandler {
	return &MCPOAuthHandler{oauth: oauth, mcpManager: mcpManager, svc: svc, gate: gate}
}

func mcpOAuthPrincipalsFromContext(ctx *gin.Context) (tokenPrincipal types.Principal, gateUserID string) {
	raw, _ := types.PrincipalFromContext(ctx.Request.Context())
	raw = raw.Normalize()
	tokenPrincipal = types.MCPOAuthPrincipalFromContext(ctx.Request.Context())
	if raw.Valid() {
		gateUserID = raw.StorageID()
	}
	return tokenPrincipal, gateUserID
}

type mcpOAuthAuthorizeRequest struct {
	// RedirectURI is the absolute backend callback URL registered with the
	// authorization server (e.g. https://host/api/v1/mcp-services/oauth/callback).
	RedirectURI string `json:"redirect_uri"`
	// FrontendRedirect is where the callback bounces the browser when done
	// (e.g. the MCP settings page). Optional; defaults to "/".
	FrontendRedirect string `json:"frontend_redirect"`
}

// AuthorizeURL begins authorization and returns the URL the browser must open.
//
// AuthorizeURL godoc
// @Summary      Start MCP OAuth authorization
// @Description  Run discovery and dynamic client registration for an OAuth MCP service and return the authorization URL
// @Description  the browser should open (per current user)
// @Tags         MCP Services
// @Accept       json
// @Produce      json
// @Param        id       path      string                    true  "MCP service ID"
// @Param        request  body      map[string]interface{}    true  "{redirect_uri: string, frontend_redirect?: string}"
// @Success      200      {object}  map[string]interface{}    "{authorization_url: string, authorization_attempt: string}"
// @Failure      400      {object}  errors.ErrorResponse
// @Failure      404      {object}  errors.ErrorResponse    "MCP service not found"
// @Failure      500      {object}  errors.ErrorResponse    "Internal server error"
// @Security     Bearer
// @Router       /mcp-services/{id}/oauth/authorize-url [post]
func (h *MCPOAuthHandler) AuthorizeURL(c *gin.Context) {
	ctx := c.Request.Context()
	serviceID := c.Param("id")
	tenantID := c.GetUint64(types.TenantIDContextKey.String())
	principal, _ := mcpOAuthPrincipalsFromContext(c)
	if tenantID == 0 || !principal.Valid() {
		c.Error(errors.NewUnauthorizedError("authentication required"))
		return
	}

	var req mcpOAuthAuthorizeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewBadRequestError(err.Error()))
		return
	}
	req.RedirectURI = strings.TrimSpace(req.RedirectURI)
	if req.RedirectURI == "" {
		c.Error(errors.NewValidationError("redirect_uri is required"))
		return
	}
	if req.FrontendRedirect == "" {
		req.FrontendRedirect = "/"
	}

	service, err := h.svc.GetMCPServiceByID(ctx, tenantID, serviceID)
	if err != nil {
		writeMCPServiceError(c, err, "failed to get MCP service", logger.Fields{
			"service_id": secutils.SanitizeForLog(serviceID),
		})
		return
	}
	if !service.AuthConfig.IsOAuth() {
		c.Error(errors.NewValidationError("MCP service is not configured to use OAuth"))
		return
	}

	authURL, attemptID, err := h.oauth.StartAuthorization(
		ctx, service, tenantID, principal, req.RedirectURI, req.FrontendRedirect,
	)
	if err != nil {
		logger.ErrorWithFields(ctx, err, map[string]interface{}{
			"service_id": secutils.SanitizeForLog(serviceID),
		})
		_ = c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{
		"authorization_url":     authURL,
		"authorization_attempt": attemptID,
	}})
}

// Callback receives the authorization-server redirect. It is registered as a
// public (no-bearer) route; the opaque single-use `state` parameter
// authenticates the request. On completion it redirects the browser back to
// the frontend with the result encoded in the URL fragment.
//
// Callback godoc
// @Summary      MCP OAuth callback
// @Description  Receive the authorization server callback, exchange the code, then redirect back to the frontend
// @Tags         MCP Services
// @Param        code   query  string  false  "Authorization code"
// @Param        state  query  string  false  "State parameter"
// @Param        error  query  string  false  "Authorization error code"
// @Param        iss    query  string  false  "Issuer of the authorization server (RFC 9207)"
// @Success      302
// @Router       /mcp-services/oauth/callback [get]
func (h *MCPOAuthHandler) Callback(c *gin.Context) {
	ctx := c.Request.Context()
	state := strings.TrimSpace(c.Query("state"))
	code := strings.TrimSpace(c.Query("code"))
	providerErr := strings.TrimSpace(c.Query("error"))

	const fallbackRedirect = "/"

	if providerErr != "" {
		c.Redirect(http.StatusFound, fallbackRedirect+"#mcp_oauth_error="+urlQueryEscape(providerErr))
		return
	}
	if state == "" || code == "" {
		c.Redirect(http.StatusFound, fallbackRedirect+"#mcp_oauth_error="+urlQueryEscape("missing_code_or_state"))
		return
	}

	result, err := h.oauth.CompleteAuthorization(ctx, state, code, c.Query("iss"))
	frontendRedirect := result.FrontendRedirect
	if frontendRedirect == "" {
		frontendRedirect = fallbackRedirect
	}
	if err != nil {
		logger.Errorf(
			ctx, "MCP OAuth callback failed: tenant=%d service=%s: %v", result.TenantID, result.ServiceID, err,
		)
		c.Redirect(http.StatusFound, frontendRedirect+"#mcp_oauth_error="+urlQueryEscape("authorization_failed"))
		return
	}
	// Recycle the authorizing user's connection and any connection built with
	// a replaced OAuth client registration. Other users' connections, and the
	// tool calls in flight on them, are left alone. The browser may leave as
	// soon as it is redirected, which must not cut this short.
	if h.mcpManager != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oauthConnectionCleanupTimeout)
		_ = h.mcpManager.CloseClientsAfterAuthorization(
			cleanupCtx, result.TenantID, result.ServiceID, result.Principal,
		)
		cancel()
	}
	c.Redirect(http.StatusFound, frontendRedirect+"#mcp_oauth_result=success")
}

// Status reports whether the current user has authorized this service.
//
// Status godoc
// @Summary      Get MCP OAuth authorization status
// @Description  Return the lifecycle status of the current user's OAuth token. With authorization_attempt, only that
// @Description  authorization flow is checked
// @Tags         MCP Services
// @Produce      json
// @Param        id   path      string                  true  "MCP service ID"
// @Param        authorization_attempt  query  string  false  "Authorization attempt ID; rejects earlier tokens"
// @Success      200  {object}  map[string]interface{}  "{authorized: bool, state: string, refresh_available: bool, expires_at?: string}"
// @Security     Bearer
// @Router       /mcp-services/{id}/oauth/status [get]
func (h *MCPOAuthHandler) Status(c *gin.Context) {
	ctx := c.Request.Context()
	serviceID := c.Param("id")
	tenantID := c.GetUint64(types.TenantIDContextKey.String())
	principal, _ := mcpOAuthPrincipalsFromContext(c)
	if tenantID == 0 || !principal.Valid() {
		c.Error(errors.NewUnauthorizedError("authentication required"))
		return
	}

	attemptID := strings.TrimSpace(c.Query("authorization_attempt"))
	if attemptID != "" {
		authorized, err := h.oauth.IsAuthorizationAttemptComplete(
			ctx, tenantID, principal, serviceID, attemptID,
		)
		if err != nil {
			c.Error(errors.NewInternalServerError("failed to query authorization status: " + err.Error()))
			return
		}
		state := "pending"
		if authorized {
			state = "authorized"
		}
		c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{
			"authorized": authorized,
			"state":      state,
		}})
		return
	}

	status, err := h.oauth.AuthorizationStatus(ctx, tenantID, principal, serviceID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to query authorization status: " + err.Error()))
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": status})
}

// Revoke removes the current user's stored token and recycles their connection.
//
// Revoke godoc
// @Summary      Revoke MCP OAuth authorization
// @Description  Delete the current user's OAuth token for the specified MCP service
// @Tags         MCP Services
// @Produce      json
// @Param        id   path  string  true  "MCP service ID"
// @Success      204
// @Security     Bearer
// @Router       /mcp-services/{id}/oauth/token [delete]
func (h *MCPOAuthHandler) Revoke(c *gin.Context) {
	ctx := c.Request.Context()
	serviceID := c.Param("id")
	tenantID := c.GetUint64(types.TenantIDContextKey.String())
	principal, _ := mcpOAuthPrincipalsFromContext(c)
	if tenantID == 0 || !principal.Valid() {
		c.Error(errors.NewUnauthorizedError("authentication required"))
		return
	}

	if err := h.oauth.Revoke(ctx, tenantID, principal, serviceID); err != nil {
		c.Error(errors.NewInternalServerError("failed to revoke authorization: " + err.Error()))
		return
	}
	// Recycle this user's cached connection so a subsequent call re-authorizes.
	// Other users' connections do not use the revoked token and stay open.
	if h.mcpManager != nil {
		_ = h.mcpManager.CloseClientForPrincipal(serviceID, principal)
	}
	c.Status(http.StatusNoContent)
}

type resolveMCPOAuthBody struct {
	// ServiceID is the MCP service the pending prompt belongs to; used to
	// verify the user actually holds a token before resuming the agent.
	ServiceID string `json:"service_id" binding:"required"`
	// Decision is "authorize" (default) or "cancel" when the user skips OAuth.
	Decision string `json:"decision"`
}

// ResolveMCPOAuth resumes an agent run that paused on an in-conversation OAuth
// prompt. The frontend calls this once the per-user authorization popup has
// completed; the backend verifies a token now exists for (tenant, user,
// service) before unblocking, so a premature/failed authorization does not
// resume the tool into another failure.
//
// ResolveMCPOAuth godoc
// @Summary      Complete in-chat MCP OAuth authorization
// @Description  Called after the user completes OAuth in a conversation. Checks that the token exists, then resumes the
// @Description  agent's paused tool call
// @Tags         MCP Services
// @Accept       json
// @Produce      json
// @Param        pending_id  path  string                  true  "Pending authorization ID"
// @Param        request     body  map[string]interface{}  true  "{service_id: string}"
// @Success      200         {object}  map[string]interface{}
// @Failure      400         {object}  errors.ErrorResponse
// @Failure      409         {object}  errors.ErrorResponse  "The user has not completed authorization"
// @Security     Bearer
// @Router       /agent/mcp-oauth-resolutions/{pending_id} [post]
func (h *MCPOAuthHandler) ResolveMCPOAuth(c *gin.Context) {
	ctx := c.Request.Context()
	pendingID := c.Param("pending_id")
	tenantID := c.GetUint64(types.TenantIDContextKey.String())
	principal, gateUserID := mcpOAuthPrincipalsFromContext(c)
	if tenantID == 0 || !principal.Valid() || gateUserID == "" {
		c.Error(errors.NewUnauthorizedError("authentication required"))
		return
	}
	if h.gate == nil {
		c.Error(errors.NewInternalServerError("OAuth gate is not configured"))
		return
	}

	var body resolveMCPOAuthBody
	if err := c.ShouldBindJSON(&body); err != nil {
		c.Error(errors.NewBadRequestError(err.Error()))
		return
	}
	serviceID := strings.TrimSpace(body.ServiceID)
	if serviceID == "" {
		c.Error(errors.NewValidationError("service_id is required"))
		return
	}

	decision := strings.TrimSpace(strings.ToLower(body.Decision))
	if decision == "" {
		decision = "authorize"
	}

	switch decision {
	case "cancel", "reject", "skip":
		if err := h.gate.Resolve(tenantID, gateUserID, pendingID, approval.Decision{
			Approved: false,
			Reason:   "user canceled",
		}); err != nil {
			switch {
			case stderrors.Is(err, approval.ErrPendingNotFound):
				c.Error(errors.NewNotFoundError("pending authorization not found or already completed"))
			case stderrors.Is(err, approval.ErrAlreadyResolved):
				c.Error(errors.NewBadRequestError("pending authorization already resolved (timeout / cancel raced your action)"))
			case stderrors.Is(err, approval.ErrTenantMismatch):
				c.Error(errors.NewBadRequestError("workspace mismatch"))
			case stderrors.Is(err, approval.ErrUserMismatch):
				c.Error(errors.NewBadRequestError("user mismatch: only the session owner may resolve this prompt"))
			default:
				logger.ErrorWithFields(ctx, err, map[string]interface{}{
					"pending_id": secutils.SanitizeForLog(pendingID),
				})
				c.Error(errors.NewInternalServerError(err.Error()))
			}
			return
		}
		c.JSON(http.StatusOK, gin.H{"success": true})
		return
	case "authorize":
		// continue below
	default:
		c.Error(errors.NewBadRequestError("decision must be authorize or cancel"))
		return
	}

	// Only resume once the user genuinely holds a token; otherwise the retry
	// would just fail again with another authorization-required error.
	authorized, err := h.oauth.IsAuthorized(ctx, tenantID, principal, serviceID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to verify authorization: " + err.Error()))
		return
	}
	if !authorized {
		c.Error(errors.NewConflictError("authorization not completed yet for this MCP service"))
		return
	}

	if err := h.gate.Resolve(tenantID, gateUserID, pendingID, approval.Decision{Approved: true}); err != nil {
		switch {
		case stderrors.Is(err, approval.ErrPendingNotFound):
			c.Error(errors.NewNotFoundError("pending authorization not found or already completed"))
		case stderrors.Is(err, approval.ErrAlreadyResolved):
			c.Error(errors.NewBadRequestError("pending authorization already resolved (timeout / cancel raced your action)"))
		case stderrors.Is(err, approval.ErrTenantMismatch):
			c.Error(errors.NewBadRequestError("workspace mismatch"))
		case stderrors.Is(err, approval.ErrUserMismatch):
			c.Error(errors.NewBadRequestError("user mismatch: only the session owner may resolve this prompt"))
		default:
			logger.ErrorWithFields(ctx, err, map[string]interface{}{
				"pending_id": secutils.SanitizeForLog(pendingID),
			})
			c.Error(errors.NewInternalServerError(err.Error()))
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// CancelMCPOAuth lets the user skip an in-conversation OAuth prompt without
// completing authorization. This unblocks the paused agent with a denial.
//
// CancelMCPOAuth godoc
// @Summary      Skip in-chat MCP OAuth authorization
// @Description  The user skips OAuth authorization, unblocking the agent
// @Tags         MCP Services
// @Produce      json
// @Param        pending_id  path  string  true  "Pending authorization ID"
// @Success      200         {object}  map[string]interface{}
// @Failure      404         {object}  errors.ErrorResponse
// @Security     Bearer
// @Router       /agent/mcp-oauth-resolutions/{pending_id}/cancel [post]
func (h *MCPOAuthHandler) CancelMCPOAuth(c *gin.Context) {
	ctx := c.Request.Context()
	pendingID := c.Param("pending_id")
	tenantID := c.GetUint64(types.TenantIDContextKey.String())
	_, gateUserID := mcpOAuthPrincipalsFromContext(c)
	if tenantID == 0 || strings.TrimSpace(gateUserID) == "" {
		c.Error(errors.NewUnauthorizedError("authentication required"))
		return
	}
	if h.gate == nil {
		c.Error(errors.NewInternalServerError("OAuth gate is not configured"))
		return
	}

	if err := h.gate.Resolve(tenantID, gateUserID, pendingID, approval.Decision{
		Approved: false,
		Reason:   "user canceled",
	}); err != nil {
		switch {
		case stderrors.Is(err, approval.ErrPendingNotFound):
			c.Error(errors.NewNotFoundError("pending authorization not found or already completed"))
		case stderrors.Is(err, approval.ErrAlreadyResolved):
			c.Error(errors.NewBadRequestError("pending authorization already resolved (timeout / cancel raced your action)"))
		case stderrors.Is(err, approval.ErrTenantMismatch):
			c.Error(errors.NewBadRequestError("workspace mismatch"))
		case stderrors.Is(err, approval.ErrUserMismatch):
			c.Error(errors.NewBadRequestError("user mismatch: only the session owner may resolve this prompt"))
		default:
			logger.ErrorWithFields(ctx, err, map[string]interface{}{
				"pending_id": secutils.SanitizeForLog(pendingID),
			})
			c.Error(errors.NewInternalServerError(err.Error()))
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}
