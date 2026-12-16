package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"os"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"wirety/internal/adapters/api"
	"wirety/internal/adapters/api/middleware"
	"wirety/internal/audit"
	"wirety/internal/adapters/db/memory"
	pgrepo "wirety/internal/adapters/db/postgres"
	appauth "wirety/internal/application/auth"
	appdns "wirety/internal/application/dns"
	appgroup "wirety/internal/application/group"
	"wirety/internal/application/ipam"
	appnetwork "wirety/internal/application/network"
	apppolicy "wirety/internal/application/policy"
	approute "wirety/internal/application/route"
	"wirety/internal/config"
	domainauth "wirety/internal/domain/auth"
	domainipam "wirety/internal/domain/ipam"
	domainnetwork "wirety/internal/domain/network"
)

//	@title			Wirety Server API
//	@version		1.0
//	@description	WireGuard network management API with hexagonal architecture
//	@termsOfService	http://swagger.io/terms/

//	@contact.name	API Support
//	@contact.url	http://www.wirety.io/support
//	@contact.email	support@wirety.io

//	@license.name	MIT
//	@license.url	https://opensource.org/licenses/MIT

//	@host		localhost:8080
//	@BasePath	/api/v1

//	@securityDefinitions.apikey	BearerAuth
//	@in							header
//	@name						Authorization
//	@description				Type "Bearer" followed by a space and JWT token.

func main() {
	// Load configuration first so log settings are available immediately.
	cfg := config.LoadConfig()

	// Configure zerolog level and format.
	configureLogger(cfg.LogLevel, cfg.LogFormat)

	// Validate auth configuration — fail fast on invalid combinations.
	if err := cfg.Auth.Validate(); err != nil {
		log.Fatal().Err(err).Msg("invalid auth configuration")
	}

	// Initialize audit logger
	audit.Init(cfg.AuditLog)

	log.Info().
		Str("http_port", cfg.HTTPPort).
		Bool("auth_enabled", cfg.Auth.Enabled).
		Str("issuer_url", cfg.Auth.IssuerURL).
		Strs("cors_origins", cfg.CORSOrigins).
		Msg("Starting Wirety server")

	for _, origin := range cfg.CORSOrigins {
		if origin == "*" && cfg.Auth.Enabled {
			log.Warn().Msg("CORS_ORIGIN contains '*' while OIDC auth is enabled - set CORS_ORIGIN to your frontend URL(s) in production")
			break
		}
	}

	// Initialize repositories (choose Postgres or in-memory)
	var networkRepo domainnetwork.Repository
	var ipamRepo domainipam.Repository
	var userRepo domainauth.Repository
	var groupRepo domainnetwork.GroupRepository
	var policyRepo domainnetwork.PolicyRepository
	var routeRepo domainnetwork.RouteRepository
	var dnsRepo domainnetwork.DNSRepository
	var db *sql.DB

	if cfg.Database.Enabled {
		log.Info().Msg("Initializing Postgres repositories")
		var err error
		db, err = sql.Open("postgres", cfg.Database.DSN)
		if err != nil {
			log.Fatal().Err(err).Msg("open postgres")
		}
		db.SetMaxOpenConns(10)
		db.SetMaxIdleConns(5)
		db.SetConnMaxLifetime(30 * time.Minute)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			log.Fatal().Err(err).Msg("ping postgres")
		}
		// migrations
		if err := pgrepo.RunMigrations(ctx, db, cfg.Database.Migrations); err != nil {
			log.Fatal().Err(err).Msg("run migrations")
		}
		networkRepo = pgrepo.NewNetworkRepository(db)
		var ipErr error
		ipamRepo, ipErr = pgrepo.NewIPAMRepository(ctx, db)
		if ipErr != nil {
			log.Fatal().Err(ipErr).Msg("init ipam repository")
		}
		userRepo = pgrepo.NewUserRepository(db)
		groupRepo = pgrepo.NewGroupRepository(db)
		policyRepo = pgrepo.NewPolicyRepository(db)
		routeRepo = pgrepo.NewRouteRepository(db)
		dnsRepo = pgrepo.NewDNSRepository(db)
	} else {
		log.Warn().Msg("DB disabled - using in-memory repositories")
		networkRepo = memory.NewRepository()
		ipamRepo = memory.NewIPAMRepository(context.Background())
		userRepo = memory.NewUserRepository()
		// TODO: Implement in-memory group repository
		groupRepo = nil
		policyRepo = nil
		routeRepo = nil
		dnsRepo = nil
	}

	// Initialize services
	networkService := appnetwork.NewService(networkRepo, ipamRepo, userRepo, groupRepo, routeRepo, dnsRepo, policyRepo)
	if recordRepo, ok := dnsRepo.(domainnetwork.DNSRecordRepository); ok {
		networkService.SetDNSRecordRepository(recordRepo)
	}
	if r, ok := networkRepo.(interface{ SetCaptivePortalSessionTTL(time.Duration) }); ok {
		r.SetCaptivePortalSessionTTL(cfg.CaptivePortalSessionTTL)
		log.Info().Dur("captive_portal_session_ttl", cfg.CaptivePortalSessionTTL).Msg("captive portal session duration")
	}
	networkService.SetCaptivePortalIdleTimeout(cfg.CaptivePortalIdleTimeout)
	log.Info().Dur("captive_portal_idle_timeout", cfg.CaptivePortalIdleTimeout).Msg("captive portal session idle timeout")
	if events, ok := networkRepo.(domainnetwork.CaptivePortalEventRepository); ok {
		networkService.SetCaptivePortalEventRepository(events)
	}
	ipamService := ipam.NewService()

	var authService *appauth.Service
	if cfg.Auth.Enabled {
		authService = appauth.NewService(&cfg.Auth, userRepo)
		log.Info().Msg("OIDC authentication enabled")
	} else {
		// Simple auth mode: use AUTH_PASSWORD env var or generate a random one
		if cfg.Auth.AdminPassword != "" {
			log.Info().Msg("Simple auth enabled - using AUTH_PASSWORD from environment")
		} else {
			cfg.Auth.AdminPassword = generateAdminPassword()
			log.Warn().
				Str("username", "admin").
				Str("password", cfg.Auth.AdminPassword).
				Msg("Simple auth enabled - generated admin password (set AUTH_PASSWORD env var to use a fixed password)")
		}

		// Ensure admin user exists in the repository
		if _, err := userRepo.GetUser("admin"); err != nil {
			adminUser := &domainauth.User{
				ID:                 "admin",
				Email:              "admin@wirety.local",
				Name:               "Administrator",
				Role:               domainauth.RoleAdministrator,
				AuthorizedNetworks: []string{},
			}
			if createErr := userRepo.CreateUser(adminUser); createErr != nil {
				log.Fatal().Err(createErr).Msg("Failed to create admin user")
			}
		}
	}

	// Initialize group service
	var groupService api.GroupService
	if groupRepo != nil && routeRepo != nil {
		groupService = appgroup.NewService(groupRepo, networkRepo, routeRepo)
	}

	// Initialize policy service
	var policyService api.PolicyService
	if policyRepo != nil && routeRepo != nil {
		policyServiceImpl := apppolicy.NewService(policyRepo, groupRepo, networkRepo, routeRepo)
		policyService = api.NewPolicyServiceAdapter(policyServiceImpl)
		// Set policy service on network service for iptables rule generation
		networkService.SetPolicyService(policyServiceImpl)
	}

	// Initialize route service
	var routeService api.RouteService
	if routeRepo != nil {
		routeService = approute.NewService(routeRepo, groupRepo, networkRepo)
	}

	// Initialize DNS service
	var dnsService api.DNSService
	if dnsRepo != nil {
		dnsServiceImpl := appdns.NewService(dnsRepo, routeRepo, networkRepo)
		if recordRepo, ok := dnsRepo.(domainnetwork.DNSRecordRepository); ok {
			dnsServiceImpl.SetRecordRepository(recordRepo)
		}
		dnsService = api.NewDNSServiceAdapter(dnsServiceImpl)
	}

	// Initialize API handler
	handler := api.NewHandler(networkService, ipamService, authService, groupService, policyService, routeService, dnsService, groupRepo, userRepo, &cfg.Auth)

	// Setup Gin router
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(middleware.RequestLogger())

	// Configure CORS — enable credentials only when no wildcard origin is present
	allowCredentials := true
	for _, origin := range cfg.CORSOrigins {
		if origin == "*" {
			allowCredentials = false
			break
		}
	}
	corsConfig := cors.Config{
		AllowOrigins:     cfg.CORSOrigins,
		AllowMethods:     []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Origin", "Content-Type", "Accept", "Authorization"},
		ExposeHeaders:    []string{"Content-Length"},
		AllowCredentials: allowCredentials,
	}
	r.Use(cors.New(corsConfig))

	// Setup authentication middleware
	authMiddleware := middleware.AuthMiddleware(authService, userRepo, &cfg.Auth)
	requireAdmin := middleware.RequireAdmin()
	requireNetworkAccess := middleware.RequireNetworkAccess()

	// Register routes with middleware
	handler.RegisterRoutes(r, authMiddleware, requireAdmin, requireNetworkAccess)

	// Background cleanup.
	// Two cadences:
	//   • Hourly: long-lived state (user sessions, whitelist TTL).
	//   • Every 2 minutes: captive portal tokens (10 min TTL) and endpoint
	//     denylist (24 h TTL).  The token cleanup also walks unconsumed-and-
	//     expired tokens to record strikes against peers that abandoned auth.
	go func() {
		hourly := time.NewTicker(time.Hour)
		defer hourly.Stop()
		fast := time.NewTicker(2 * time.Minute)
		defer fast.Stop()
		for {
			select {
			case <-hourly.C:
				if err := userRepo.CleanupExpiredSessions(); err != nil {
					log.Warn().Err(err).Msg("Session cleanup failed")
				}
			case <-fast.C:
				// Every 2 min so an expired captive-portal session is recorded
				// promptly in the peer's access history.
				if err := networkService.CleanupExpiredCaptivePortalWhitelist(context.Background()); err != nil {
					log.Warn().Err(err).Msg("Captive portal whitelist cleanup failed")
				}
				if err := networkService.CleanupExpiredCaptivePortalTokens(context.Background()); err != nil {
					log.Warn().Err(err).Msg("Captive portal token cleanup failed")
				}
				if err := networkService.CleanupExpiredEndpointDenylist(context.Background()); err != nil {
					log.Warn().Err(err).Msg("Endpoint denylist cleanup failed")
				}
			}
		}
	}()

	// Start server
	log.Info().Msgf("Starting Wirety server on port %s", cfg.HTTPPort)
	if err := r.Run(":" + cfg.HTTPPort); err != nil {
		log.Fatal().Err(err).Msg("Failed to start server")
	}
}

func generateAdminPassword() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		log.Fatal().Err(err).Msg("Failed to generate admin password")
	}
	return hex.EncodeToString(b)
}

// configureLogger sets the global zerolog level and output format.
// level: trace|debug|info|warn|error|fatal (default: info)
// format: json|text (default: text — coloured console writer)
func configureLogger(level, format string) {
	zerolog.TimeFieldFormat = zerolog.TimeFormatUnix

	lvl, err := zerolog.ParseLevel(level)
	if err != nil {
		lvl = zerolog.InfoLevel
	}
	zerolog.SetGlobalLevel(lvl)

	if format == "json" {
		log.Logger = zerolog.New(os.Stderr).With().Timestamp().Logger()
	} else {
		log.Logger = zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr}).With().Timestamp().Logger()
	}
}

// ctxWithLog creates a basic context for db operations (placeholder for structured contexts)
