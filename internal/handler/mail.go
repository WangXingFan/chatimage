package handler

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/WangXingFan/chatimage/internal/mailbox"
	"github.com/WangXingFan/chatimage/internal/repository"
	"github.com/WangXingFan/chatimage/internal/service"
	"github.com/gin-gonic/gin"
)

type MailHandler struct{ service *service.MailService }

func NewMailHandler(service *service.MailService) *MailHandler { return &MailHandler{service} }

func (h *MailHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.GET("/mail/types", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"types": mailbox.Types}) })
	router.GET("/mail/providers", h.providers)
	router.POST("/mail/providers", h.saveProvider)
	router.POST("/mail/providers/:id", h.saveProvider)
	router.DELETE("/mail/providers/:id", h.deleteProvider)
	router.GET("/mail/mailboxes", h.mailboxes)
	router.POST("/mail/mailboxes", h.createMailbox)
	router.DELETE("/mail/mailboxes", h.deleteMailboxes)
	router.DELETE("/mail/mailboxes/:id", h.deleteMailbox)
	router.GET("/mail/mailboxes/:id/messages", h.messages)
}

func mailProviderResponse(item repository.MailProvider) gin.H {
	values, secrets := map[string]string{}, map[string]bool{}
	definition, _ := mailbox.Type(item.Type)
	for _, field := range definition.Fields {
		if mailbox.IsSecret(field) {
			secrets[field.Key] = item.Config[field.Key] != ""
		} else {
			values[field.Key] = item.Config[field.Key]
		}
	}
	return gin.H{"id": item.ID, "name": item.Name, "type": item.Type, "enabled": item.Enabled, "config": values, "secrets": secrets}
}

func mailResult(c *gin.Context, result any, err error) {
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, repository.ErrNotFound) {
			status = http.StatusNotFound
		}
		writeError(c, status, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (h *MailHandler) providers(c *gin.Context) {
	providers, err := h.service.Providers(c.Request.Context())
	result := []gin.H{}
	for _, item := range providers {
		result = append(result, mailProviderResponse(item))
	}
	mailResult(c, gin.H{"providers": result}, err)
}

func (h *MailHandler) saveProvider(c *gin.Context) {
	var body struct {
		Name    string            `json:"name"`
		Type    string            `json:"type" binding:"required"`
		Enabled bool              `json:"enabled"`
		Config  map[string]string `json:"config"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		mailResult(c, nil, err)
		return
	}
	item, err := h.service.SaveProvider(c.Request.Context(), c.Param("id"), body.Name, body.Type, body.Enabled, body.Config)
	mailResult(c, gin.H{"provider": mailProviderResponse(item)}, err)
}

func (h *MailHandler) deleteProvider(c *gin.Context) {
	mailResult(c, gin.H{"success": true}, h.service.DeleteProvider(c.Request.Context(), c.Param("id")))
}

func (h *MailHandler) mailboxes(c *gin.Context) {
	filter := repository.MailboxFilter{
		ProviderID: c.Query("provider_id"), Query: strings.TrimSpace(c.Query("query")),
		FailedOnly: c.Query("failed_only") == "true",
	}
	// 旧客户端未传分页参数时仍返回全部匹配结果。
	if c.Query("page") != "" || c.Query("page_size") != "" {
		filter.Page = max(1, intQuery(c.Query("page"), 1))
		filter.Size = min(100, max(1, intQuery(c.Query("page_size"), 20)))
	}
	for key, target := range map[string]*time.Time{"from": &filter.From, "before": &filter.Before} {
		if value := c.Query(key); value != "" {
			parsed, err := time.Parse(time.RFC3339, value)
			if err != nil {
				mailResult(c, nil, errors.New("接入时间格式无效"))
				return
			}
			*target = parsed.UTC()
		}
	}
	items, err := h.service.ListMailboxes(c.Request.Context(), filter)
	mailResult(c, items, err)
}

func (h *MailHandler) createMailbox(c *gin.Context) {
	var body struct {
		ProviderID string `json:"provider_id" binding:"required"`
		Username   string `json:"username"`
		Address    string `json:"address"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		mailResult(c, nil, err)
		return
	}
	item, err := h.service.CreateMailbox(c.Request.Context(), body.ProviderID, body.Username, body.Address)
	mailResult(c, gin.H{"mailbox": item}, err)
}

func (h *MailHandler) deleteMailbox(c *gin.Context) {
	mailResult(c, gin.H{"success": true}, h.service.DeleteMailbox(c.Request.Context(), c.Param("id")))
}

func (h *MailHandler) deleteMailboxes(c *gin.Context) {
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		mailResult(c, nil, errors.New("请选择要移除的邮箱"))
		return
	}
	removed, err := h.service.DeleteMailboxes(c.Request.Context(), body.IDs)
	mailResult(c, gin.H{"removed": removed}, err)
}

func (h *MailHandler) messages(c *gin.Context) {
	items, err := h.service.Messages(c.Request.Context(), c.Param("id"))
	mailResult(c, gin.H{"messages": items}, err)
}
