package main

import (
	"context"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"

	"duo/chat-service/internal/auth"
	"duo/chat-service/internal/chat"
	"duo/chat-service/internal/config"
	"duo/chat-service/internal/db"
	"duo/chat-service/internal/media"
	"duo/chat-service/internal/notify"
	"duo/chat-service/internal/realtime"
	"duo/chat-service/internal/sync"
	"duo/chat-service/internal/ws"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg := config.Load()

	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database connection failed: %v", err)
	}
	defer pool.Close()

	if err := db.Migrate(ctx, pool); err != nil {
		log.Fatalf("migration failed: %v", err)
	}

	bus, err := realtime.NewBus(cfg.RedisURL)
	if err != nil {
		log.Fatalf("redis connection failed: %v", err)
	}
	defer bus.Close()

	store := chat.NewStore(pool)
	notifyClient := notify.NewClient(cfg.MonolithURL, cfg.InternalToken)
	uploader := media.Uploader{
		CloudName: cfg.CloudinaryCloudName,
		APIKey:    cfg.CloudinaryAPIKey,
		APISecret: cfg.CloudinaryAPISecret,
		Folder:    cfg.CloudinaryChatDir,
	}

	hub := ws.NewHub(bus)
	go hub.Run(ctx)

	router := gin.Default()
	router.Use(cors.New(cors.Config{
		AllowOrigins:     cfg.CORSOrigins,
		AllowMethods:     []string{"GET", "POST", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Authorization", "Content-Type"},
		AllowCredentials: true,
	}))

	router.GET("/health/", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })

	// Serve API documentation
	router.StaticFile("/docs", "./docs.html")
	router.StaticFile("/openapi.yaml", "./openapi.yaml")

	handlers := chat.NewHandlers(store, bus, notifyClient, uploader, cfg.JWTSecret)
	api := router.Group("/api/chat", auth.RequireAuth(cfg.JWTSecret))
	handlers.Register(api)

	// Trailing slash matches the frontend's getChatWebSocketUrl() (DuoFrontend/lib/chatWebSocket.ts),
	// which builds /ws/chat/:id/ the same way Django's urlpattern does — Gin does not
	// redirect trailing-slash mismatches for a WebSocket upgrade request, so this must match exactly.
	router.GET("/ws/chat/:id/", auth.RequireAuth(cfg.JWTSecret), ws.Handler(ws.Deps{
		Hub: hub, Store: store, Bus: bus, Notify: notifyClient,
	}))

	syncHandlers := sync.NewHandlers(store)
	internalGroup := router.Group("/internal", sync.RequireInternalToken(cfg.InternalToken))
	syncHandlers.Register(internalGroup)

	srv := &http.Server{Addr: ":" + cfg.Port, Handler: router}
	go func() {
		log.Printf("chat-service listening on :%s", cfg.Port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server failed: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown error: %v", err)
	}
}
