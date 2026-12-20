package handler

import (
	"net/http"

	"github.com/WangXingFan/chatimage/internal/service"
	"github.com/gin-gonic/gin"
)

type RegisterHandler struct{ service *service.RegisterService }

func NewRegisterHandler(service *service.RegisterService) *RegisterHandler {
	return &RegisterHandler{service: service}
}

func (h *RegisterHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.GET("/register", h.get)
	router.POST("/register", h.update)
	router.POST("/register/start", h.start)
	router.POST("/register/stop", h.stop)
	router.POST("/register/reset", h.reset)
}

func (h *RegisterHandler) get(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"register": h.service.Snapshot()})
}

func (h *RegisterHandler) update(c *gin.Context) {
	var body service.RegisterConfig
	if err := c.ShouldBindJSON(&body); err != nil {
		registerResult(c, service.RegisterSnapshot{}, err)
		return
	}
	snapshot, err := h.service.Update(body)
	registerResult(c, snapshot, err)
}

func (h *RegisterHandler) start(c *gin.Context) {
	snapshot, err := h.service.Start()
	registerResult(c, snapshot, err)
}

func (h *RegisterHandler) stop(c *gin.Context) {
	registerResult(c, h.service.Stop(), nil)
}

func (h *RegisterHandler) reset(c *gin.Context) {
	snapshot, err := h.service.Reset()
	registerResult(c, snapshot, err)
}

func registerResult(c *gin.Context, snapshot service.RegisterSnapshot, err error) {
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"register": snapshot})
}
