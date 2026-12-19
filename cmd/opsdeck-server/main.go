package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"opsdeck/internal/agent"
	"opsdeck/internal/agenthub"
	"opsdeck/internal/auth"
	"opsdeck/internal/backup"
	"opsdeck/internal/cache"
	"opsdeck/internal/config"
	"opsdeck/internal/db"
	"opsdeck/internal/devices"
	"opsdeck/internal/docker"
	"opsdeck/internal/github"
	"opsdeck/internal/httpapi"
	"opsdeck/internal/monitor"
	"opsdeck/internal/prbot"
	"opsdeck/internal/push"
)

var validPGDBRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,63}$`)

func translateHostPath(raw string) string {
	cleaned := filepath.Clean(strings.TrimSpace(raw))
	if cleaned == "" {
		return ""
	}
	const deployHome = "/home/deploy"
	const hostFSMount = "/host-fs/home-deploy"
	if cleaned == deployHome || strings.HasPrefix(cleaned, deployHome+"/") {
		if info, err := os.Stat(hostFSMount); err == nil && info.IsDir() {
			rel := strings.TrimPrefix(cleaned, deployHome)
			return filepath.Join(hostFSMount, rel)
		}
	}
	return cleaned
}

func firstDir(candidates ...string) string {
	for _, raw := range candidates {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		mapped := translateHostPath(raw)
		if info, err := os.Stat(mapped); err == nil && info.IsDir() {
			return mapped
		}
	}
	return ""
}

func discoverMountRoot(ctx context.Context, remoteDocker *docker.Client, containerName string, destCandidates ...string) string {
	if remoteDocker == nil {
		return ""
	}
	mounts, err := remoteDocker.ContainerMounts(ctx, containerName)
	if err != nil || len(mounts) == 0 {
		return ""
	}
	for _, dst := range destCandidates {
		if src := mounts[dst]; src != "" {
			mapped := translateHostPath(src)
			if info, serr := os.Stat(mapped); serr == nil && info.IsDir() {
				return mapped
			}
		}
	}
	return ""
}

func resolveBiznetBackupSources(ctx context.Context, cfg config.ServerConfig, remoteDocker *docker.Client) []backup.StageSource {
	discoverCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	infraDir := firstDir(
		cfg.SyncInfraDir,
		"/home/deploy/services/infra",
		"/home/deploy/infra",
	)

	servicesDir := firstDir("/home/deploy/services")
	scriptsDir := firstDir("/home/deploy/scripts")
	secretsDir := firstDir("/home/deploy/secrets")
	sitesDir := firstDir("/home/deploy/sites")

	datasetsMount := discoverMountRoot(discoverCtx, remoteDocker, "infra-whanjir-backend-1", "/app/data/datasets")
	whanjirParent := ""
	if datasetsMount != "" {
		whanjirParent = filepath.Dir(datasetsMount)
	}
	whanjirDir := firstDir(
		cfg.SyncWhanjirDir,
		whanjirParent,
		discoverMountRoot(discoverCtx, remoteDocker, "infra-whanjir-backend-1", "/app/data", "/data"),
		"/home/deploy/whanjir-backend-state",
		"/home/deploy/services/whanjir-backend/data",
		"/home/deploy/services/infra/whanjir-backend/data",
		"/home/deploy/whanjir-backend/data",
	)

	var sources []backup.StageSource
	if infraDir != "" {
		sources = append(sources, backup.StageSource{
			Name:      "infra",
			SourceDir: infraDir,
		})
	}
	if servicesDir != "" {
		// Captures all services and their configs under /home/deploy/services.
		sources = append(sources, backup.StageSource{
			Name:      "services",
			SourceDir: servicesDir,
		})
	} else {
		prSocialDir := firstDir(
			cfg.SyncPrSocialDir,
			discoverMountRoot(discoverCtx, remoteDocker, "infra-pr-social-automation-1", "/app"),
			"/home/deploy/services/pr-social-automation",
			"/home/deploy/services/pr.social-automation",
			"/home/deploy/services/infra/pr-social-automation",
		)
		portfolioDir := firstDir(
			cfg.SyncPortfolioDir,
			discoverMountRoot(discoverCtx, remoteDocker, "infra-portfolio-1", "/usr/share/nginx/html", "/app/dist"),
			"/home/deploy/services/portfolio/dist",
			"/home/deploy/services/infra/portfolio/dist",
			"/home/deploy/portfolio/dist",
		)
		if prSocialDir != "" {
			sources = append(sources, backup.StageSource{
				Name:           "pr_social",
				SourceDir:      prSocialDir,
				AllowedSubdirs: []string{"data", "profiles"},
			})
		}
		if portfolioDir != "" {
			sources = append(sources, backup.StageSource{
				Name:      "portfolio_dist",
				SourceDir: portfolioDir,
			})
		}
		if strings.TrimSpace(cfg.DataDir) != "" {
			sources = append(sources, backup.StageSource{
				Name:      "opsdeck",
				SourceDir: cfg.DataDir,
			})
		}
	}
	if whanjirDir != "" {
		sources = append(sources, backup.StageSource{
			Name:           "whanjir_state",
			SourceDir:      whanjirDir,
			AllowedSubdirs: []string{"datasets", "outputs"},
		})
	}
	if scriptsDir != "" {
		sources = append(sources, backup.StageSource{
			Name:      "scripts",
			SourceDir: scriptsDir,
		})
	}
	if secretsDir != "" {
		sources = append(sources, backup.StageSource{
			Name:      "secrets",
			SourceDir: secretsDir,
		})
	}
	if sitesDir != "" {
		sources = append(sources, backup.StageSource{
			Name:      "sites",
			SourceDir: sitesDir,
		})
	}
	for _, entry := range strings.Split(cfg.BackupExtraDirs, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, rawPath, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		rawPath = strings.TrimSpace(rawPath)
		if name == "" || rawPath == "" {
			continue
		}
		if resolved := firstDir(rawPath); resolved != "" {
			sources = append(sources, backup.StageSource{
				Name:      name,
				SourceDir: resolved,
			})
		}
	}
	return sources
}

var validMySQLDBRe = regexp.MustCompile(`^[a-zA-Z0-9_$-]{1,64}$`)

var mysqlSystemDBs = map[string]bool{
	"information_schema": true,
	"mysql":              true,
	"performance_schema": true,
	"sys":                true,
}

func isPostgresContainer(name, image string, env map[string]string) bool {
	lowerName := strings.ToLower(name)
	lowerImg := strings.ToLower(image)
	if strings.Contains(lowerName, "pgbouncer") || strings.Contains(lowerImg, "pgbouncer") {
		return false
	}
	if strings.Contains(lowerImg, "postgres") || strings.Contains(lowerImg, "postgis") || strings.Contains(lowerImg, "pgvector") || strings.Contains(lowerImg, "timescaledb") {
		return true
	}
	// Only match server-specific env vars (never POSTGRES_USER/POSTGRES_DB, which app containers inherit via env_file).
	if env != nil && (strings.TrimSpace(env["PGDATA"]) != "" || strings.TrimSpace(env["PG_VERSION"]) != "" || strings.TrimSpace(env["PG_MAJOR"]) != "") {
		return true
	}
	return false
}

func isMySQLContainer(name, image string, env map[string]string) bool {
	lowerName := strings.ToLower(name)
	lowerImg := strings.ToLower(image)
	if strings.Contains(lowerName, "phpmyadmin") || strings.Contains(lowerImg, "phpmyadmin") {
		return false
	}
	if strings.Contains(lowerImg, "mysql") || strings.Contains(lowerImg, "mariadb") {
		return true
	}
	// Only match server-specific env vars (never MYSQL_ROOT_PASSWORD, which app containers may inherit via env_file).
	if env != nil && (strings.TrimSpace(env["MYSQL_VERSION"]) != "" || strings.TrimSpace(env["MYSQL_MAJOR"]) != "" || strings.TrimSpace(env["MARIADB_VERSION"]) != "") {
		return true
	}
	return false
}

func makeBiznetDBDumper(cfg config.ServerConfig, remoteDocker *docker.Client) backup.DBDumper {
	return func(ctx context.Context, destDir string) ([]string, error) {
		if remoteDocker == nil {
			return nil, fmt.Errorf("remote docker client unavailable for database dump")
		}

		primaryPG := strings.TrimSpace(cfg.SyncPostgresContainer)
		if primaryPG == "" {
			primaryPG = "infra-postgres-1"
		}

		type pgTarget struct {
			container string
			user      string
			explicit  bool
		}
		type mysqlTarget struct {
			container string
		}

		var pgTargets []pgTarget
		var mysqlTargets []mysqlTarget
		seenPG := make(map[string]bool)

		running, listErr := remoteDocker.ListRunningContainers(ctx)
		if listErr != nil {
			log.Printf("[backup] list running containers failed, falling back to %s: %v", primaryPG, listErr)
		} else {
			for _, ctr := range running {
				env, _ := remoteDocker.ContainerEnv(ctx, ctr.Name)
				if isPostgresContainer(ctr.Name, ctr.Image, env) || ctr.Name == primaryPG {
					user := strings.TrimSpace(env["POSTGRES_USER"])
					if ctr.Name == primaryPG && strings.TrimSpace(cfg.SyncPostgresUser) != "" {
						user = strings.TrimSpace(cfg.SyncPostgresUser)
					}
					if user == "" {
						user = "postgres"
					}
					pgTargets = append(pgTargets, pgTarget{
						container: ctr.Name,
						user:      user,
						explicit:  ctr.Name == primaryPG,
					})
					seenPG[ctr.Name] = true
					continue
				}
				if isMySQLContainer(ctr.Name, ctr.Image, env) {
					mysqlTargets = append(mysqlTargets, mysqlTarget{container: ctr.Name})
				}
			}
		}

		if !seenPG[primaryPG] {
			pgUser := strings.TrimSpace(cfg.SyncPostgresUser)
			if pgUser == "" {
				if env, err := remoteDocker.ContainerEnv(ctx, primaryPG); err == nil {
					pgUser = strings.TrimSpace(env["POSTGRES_USER"])
				}
			}
			if pgUser == "" {
				pgUser = "postgres"
			}
			pgTargets = append(pgTargets, pgTarget{
				container: primaryPG,
				user:      pgUser,
				explicit:  true,
			})
		}

		dumped := make([]string, 0)

		// 1. Dump all discovered PostgreSQL containers (verified via pg_restore --list).
		for _, target := range pgTargets {
			var dbs []string
			if target.explicit && strings.TrimSpace(cfg.SyncPostgresDBs) != "" {
				for _, part := range strings.Split(cfg.SyncPostgresDBs, ",") {
					db := strings.TrimSpace(part)
					if validPGDBRe.MatchString(db) {
						dbs = append(dbs, db)
					}
				}
				sort.Strings(dbs)
			} else {
				var stdout, stderr bytes.Buffer
				err := remoteDocker.ExecStream(ctx, target.container, []string{
					"psql", "-U", target.user, "-d", "postgres", "-Atc",
					"SELECT datname FROM pg_database WHERE datistemplate = false AND datname <> 'postgres' ORDER BY datname;",
				}, &stdout, &stderr)
				if err != nil {
					detail := strings.TrimSpace(stderr.String())
					if detail == "" {
						detail = err.Error()
					}
					return nil, fmt.Errorf("list postgres databases in %s: %s", target.container, detail)
				}
				for _, line := range strings.Split(stdout.String(), "\n") {
					db := strings.TrimSpace(line)
					if validPGDBRe.MatchString(db) {
						dbs = append(dbs, db)
					}
				}
			}

			for _, db := range dbs {
				dumpName := target.container + "__" + db + ".dump"
				dumpPath := filepath.Join(destDir, dumpName)
				outFile, err := os.OpenFile(dumpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
				if err != nil {
					return nil, fmt.Errorf("create dump file for %s/%s: %w", target.container, db, err)
				}
				var errBuf bytes.Buffer
				execErr := remoteDocker.ExecStream(ctx, target.container, []string{
					"pg_dump", "-Fc", "--no-owner", "--no-acl", "-U", target.user, db,
				}, outFile, &errBuf)
				closeErr := outFile.Close()
				if execErr != nil {
					detail := strings.TrimSpace(errBuf.String())
					if detail == "" {
						detail = execErr.Error()
					}
					return nil, fmt.Errorf("pg_dump %s/%s failed: %s", target.container, db, detail)
				}
				if closeErr != nil {
					return nil, fmt.Errorf("close dump file for %s/%s: %w", target.container, db, closeErr)
				}
				dumped = append(dumped, dumpPath)
			}
		}

		// 2. Dump all discovered MySQL/MariaDB containers.
		if len(mysqlTargets) > 0 {
			mysqlDir := filepath.Join(filepath.Dir(destDir), "mysql")
			if err := os.MkdirAll(mysqlDir, 0o700); err != nil {
				return nil, fmt.Errorf("create mysql staging dir: %w", err)
			}
			for _, target := range mysqlTargets {
				var stdout, stderr bytes.Buffer
				listErr := remoteDocker.ExecStream(ctx, target.container, []string{
					"sh", "-c",
					`MYSQL_PWD="${MYSQL_ROOT_PASSWORD:-${MARIADB_ROOT_PASSWORD:-}}" mysql -uroot -N -e "SHOW DATABASES;"`,
				}, &stdout, &stderr)
				if listErr != nil {
					detail := strings.TrimSpace(stderr.String())
					if detail == "" {
						detail = listErr.Error()
					}
					return nil, fmt.Errorf("list mysql databases in %s: %s", target.container, detail)
				}

				var dbs []string
				for _, line := range strings.Split(stdout.String(), "\n") {
					db := strings.TrimSpace(line)
					if db == "" || mysqlSystemDBs[strings.ToLower(db)] {
						continue
					}
					if validMySQLDBRe.MatchString(db) {
						dbs = append(dbs, db)
					}
				}
				sort.Strings(dbs)

				for _, db := range dbs {
					dumpPath := filepath.Join(mysqlDir, target.container+"__"+db+".sql")
					outFile, err := os.OpenFile(dumpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
					if err != nil {
						return nil, fmt.Errorf("create mysql dump file for %s/%s: %w", target.container, db, err)
					}
					var errBuf bytes.Buffer
					execErr := remoteDocker.ExecStream(ctx, target.container, []string{
						"sh", "-c",
						`MYSQL_PWD="${MYSQL_ROOT_PASSWORD:-${MARIADB_ROOT_PASSWORD:-}}" mysqldump -uroot --single-transaction --routines --triggers --events --databases "$1"`,
						"_",
						db,
					}, outFile, &errBuf)
					closeErr := outFile.Close()
					if execErr != nil {
						detail := strings.TrimSpace(errBuf.String())
						if detail == "" {
							detail = execErr.Error()
						}
						return nil, fmt.Errorf("mysqldump %s/%s failed: %s", target.container, db, detail)
					}
					if closeErr != nil {
						return nil, fmt.Errorf("close mysql dump file for %s/%s: %w", target.container, db, closeErr)
					}
					dumped = append(dumped, dumpPath)
				}
			}
		}

		return dumped, nil
	}
}

func watchStandbyBackupSync(ctx context.Context, hub *agenthub.Hub) {
	if hub == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		wasConnected := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				connected := hub.DeviceStatus(agenthub.DefaultStandbyDeviceID).Connected
				if connected && !wasConnected {
					wasConnected = true
					go func() {
						time.Sleep(500 * time.Millisecond)
						if ctx.Err() != nil {
							return
						}
						_, err := hub.SendCommandToDevice(
							agenthub.DefaultStandbyDeviceID,
							agenthub.CommandPayload{Kind: "sync_backup_config"},
							10*time.Second,
						)
						if err != nil {
							log.Printf("[backup] push sync_backup_config to %s failed: %v", agenthub.DefaultStandbyDeviceID, err)
						}
					}()
				} else if !connected {
					wasConnected = false
				}
			}
		}
	}()
}

func main() {
	cfg := config.LoadServerConfig()
	store := cache.New()
	authMgr := auth.NewManagerWithDataDir(cfg.Pin, cfg.SessionSecret, cfg.DataDir)
	hub := agenthub.NewHub(cfg.AgentSecret)
	remoteDocker := docker.NewClient(cfg.ServerDockerHost)
	ghClient := github.NewClient(cfg.GitHubAccount, cfg.GitHubToken)
	ghWatcher := github.NewWatcher(cfg.DataDir)
	prClient := prbot.NewClient(cfg.PrAutomationBaseURL, cfg.PrAutomationPubURL, cfg.PrAutomationCookie, cfg.DataDir)
	pushMgr := push.NewManager(cfg.DataDir, cfg.VapidSubject)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var pgDB *db.DB
	if cfg.DatabaseURL != "" {
		var dbErr error
		pgDB, dbErr = db.Open(ctx, cfg.DatabaseURL)
		if dbErr != nil {
			log.Fatalf("postgres init failed: %v", dbErr)
		}
		defer pgDB.Close()

		if migErr := db.MigrateLegacyData(ctx, pgDB, cfg.DataDir); migErr != nil {
			log.Printf("[db] legacy migration warning: %v", migErr)
		} else {
			log.Printf("[db] PostgreSQL + pgvector connected (legacy migration checked)")
		}
		if err := authMgr.SetDB(pgDB); err != nil {
			log.Fatalf("auth db init failed: %v", err)
		}
		if err := pushMgr.SetDB(pgDB); err != nil {
			log.Fatalf("push db init failed: %v", err)
		}
		if err := prClient.SetDB(pgDB); err != nil {
			log.Fatalf("prbot db init failed: %v", err)
		}
	}

	devStore := devices.NewStore(pgDB)
	if err := devStore.EnsureSeedDevices(ctx, cfg.HubDeviceID, cfg.HubDeviceLabel, cfg.AgentSecret != ""); err != nil {
		log.Fatalf("device store seed failed: %v", err)
	}
	hub.SetDeviceStore(devStore)

	backupMgr, err := backup.NewManager(backup.ManagerConfig{
		DataDir:    filepath.Join(cfg.DataDir, "backup"),
		RunnerName: backup.RunnerBiznet,
		DBDumper:   makeBiznetDBDumper(cfg, remoteDocker),
		Sources:    resolveBiznetBackupSources(ctx, cfg, remoteDocker),
		OnAlert: func(id, severity, title, detail string) {
			if pushMgr == nil || pushMgr.GetSubscriptionCount() == 0 {
				return
			}
			// backup-sla-overdue is dispatched by monitor.Runner with persisted cooldown.
			if id == "backup-sla-overdue" {
				return
			}
			if _, perr := pushMgr.SendToAll(push.Payload{
				Title: "OpsDeck: " + title,
				Body:  detail,
				Tag:   id,
				URL:   "/?tab=backup",
			}); perr != nil {
				log.Printf("[backup] push alert %s failed: %v", id, perr)
			}
		},
	})
	if err != nil {
		log.Fatalf("backup manager init failed: %v", err)
	}
	if pgDB != nil {
		if err := backupMgr.Store().SetDB(pgDB); err != nil {
			log.Fatalf("backup db init failed: %v", err)
		}
	}
	backupMgr.Start(ctx)

	agentSys, err := agent.NewSystem(agent.BuiltinDeps{
		Config:       cfg,
		Hub:          hub,
		Devices:      devStore,
		PGDB:         pgDB,
		RemoteDocker: remoteDocker,
		GitHub:       ghClient,
		PrBot:        prClient,
		Backup:       backupMgr,
	}, pushMgr)
	if err != nil {
		log.Fatalf("agent store init failed: %v", err)
	}
	defer func() { _ = agentSys.Close() }()

	watchStandbyBackupSync(ctx, hub)

	mon := monitor.NewRunner(cfg, store, hub, remoteDocker, ghClient, ghWatcher, prClient, pushMgr, backupMgr)
	mon.SetDeviceStore(devStore)
	mon.Start(ctx)

	api := httpapi.NewServer(cfg, store, authMgr, hub, remoteDocker, ghClient, prClient, pushMgr, agentSys, backupMgr)
	api.SetDeviceStore(devStore, pgDB)
	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           api.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	log.Printf("OpsDeck Go (%s) listening on http://%s", cfg.Mode, addr)
	if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
}
