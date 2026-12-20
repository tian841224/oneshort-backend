// 用途：命令列入口。解析 `oneshort <子指令>`，載入該子指令需要的設定與 logger 後，
// 依子指令啟動 API 伺服器、排程 worker、執行資料庫 migration，或寫入參照資料（seed-catalog）與示範資料（seed）。

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	catalogdata "github.com/tian841224/oneshort-backend/db/catalog"
	"github.com/tian841224/oneshort-backend/internal/catalog"
	"github.com/tian841224/oneshort-backend/internal/guild"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/moderation"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/observability"
	"github.com/tian841224/oneshort-backend/internal/platform/redisx"
)

const usage = `usage: oneshort <command>

commands:
  api                 serve HTTP and WebSocket
  worker              run the scheduler (leader election + jobs)
  all                 api + worker in one process
  migrate up|down|status
  seed-catalog        upsert reference data (maps, raid targets, job classes)
  seed                seed demo accounts, characters, guild, parties and announcement (local or demo only)
`

// Main 是整個命令列程式；cmd/oneshort/main.go 只呼叫它。回傳值是程序的結束碼。
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, args, stdout); err != nil {
		slog.Default().ErrorContext(ctx, "指令執行失敗", slog.String("command", args[0]), slog.Any("error", err))
		if errors.Is(err, errUsage) {
			_, _ = io.WriteString(stderr, usage)
			return 2
		}
		return 1
	}
	return 0
}

var errUsage = errors.New("無效的指令")

// run 依第一個參數分派到對應的子指令；每個子指令只載入並驗證自己需要的設定。
func run(ctx context.Context, args []string, stdout io.Writer) error {
	switch args[0] {
	case "api", "worker", "all":
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		return runServer(ctx, cfg, newLogger(cfg.DBConfig), args[0])
	case "migrate":
		if len(args) != 2 {
			return errUsage
		}
		cfg, err := config.LoadDB()
		if err != nil {
			return err
		}
		return runMigrate(ctx, cfg, args[1], stdout)
	case "seed-catalog":
		if len(args) != 1 {
			return errUsage
		}
		cfg, err := config.LoadDB()
		if err != nil {
			return err
		}
		return runSeedCatalog(ctx, cfg, newLogger(cfg), stdout)
	case "seed":
		if len(args) != 1 {
			return errUsage
		}
		cfg, err := config.LoadSeed()
		if err != nil {
			return err
		}
		return runSeed(ctx, cfg, newLogger(cfg.DBConfig), stdout)
	default:
		return errUsage
	}
}

// newLogger 依環境與 log 等級建立寫到 stdout 的 logger。
func newLogger(cfg config.DBConfig) *slog.Logger {
	return observability.NewLogger(os.Stdout, string(cfg.AppEnv), cfg.SlogLevel())
}

// runServer 啟動長時間執行的服務（api、worker 或 all）。
func runServer(ctx context.Context, cfg config.Config, logger *slog.Logger, mode string) error {
	signals, err := observability.NewTelemetry(ctx, cfg, logger, http.DefaultTransport)
	if err != nil {
		return err
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := signals.Shutdown(stop); err != nil {
			logger.WarnContext(stop, "監控資料未能完整送出")
		}
	}()
	signals.Logger.InfoContext(ctx, "服務啟動中", slog.String("mode", mode), slog.Any("config", cfg))
	return withContainer(ctx, cfg, signals, func(c *Container) error {
		c.Metrics.Register(db.NewPoolCollector(c.Pool))
		stopWatchers := c.startWatchers(ctx)
		defer stopWatchers()
		switch mode {
		case "api":
			return c.RunAPI(ctx)
		case "worker":
			return c.RunWorker(ctx)
		default:
			return c.RunAll(ctx)
		}
	})
}

// withContainer 開資料庫連線池與 Redis client 並組好 Container，執行 fn，結束時釋放資源。
// Redis 連不上不會讓啟動失敗（限流會退回記憶體計算）。
func withContainer(ctx context.Context, cfg config.Config, signals *observability.Telemetry, fn func(*Container) error) error {
	pool, err := db.Open(ctx, cfg.DBURL, cfg.Environment.DB.MaxConns, "oneshort")
	if err != nil {
		return err
	}
	defer pool.Close()
	rdb, err := redisx.Open(cfg.RedisURL, "oneshort")
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()
	c, err := Build(ctx, Platform{
		Config: cfg, Logger: signals.Logger, Tracer: signals.Tracer, Clock: clock.System{}, Pool: pool, Redis: rdb,
		Metrics: observability.NewMetrics(string(cfg.AppEnv)),
	})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	return fn(c)
}

// runMigrate 執行 `oneshort migrate up|down|status`。
func runMigrate(ctx context.Context, cfg config.DBConfig, action string, stdout io.Writer) error {
	pool, err := db.OpenMigration(ctx, cfg.DBURL, 2, "oneshort-migrate")
	if err != nil {
		return err
	}
	defer pool.Close()
	m, err := db.NewMigrator(pool)
	if err != nil {
		return err
	}
	defer func() { _ = m.Close() }()

	switch action {
	case "up":
		err = m.Up(ctx)
	case "down":
		err = m.Down(ctx)
	case "status":
		statuses, serr := m.Status(ctx)
		if serr != nil {
			return serr
		}
		for _, s := range statuses {
			applied := "pending"
			if !s.AppliedAt.IsZero() {
				applied = s.AppliedAt.UTC().Format("2006-01-02 15:04:05Z")
			}
			if _, werr := fmt.Fprintf(stdout, "%d\t%s\t%s\n", s.Source.Version, applied, s.Source.Path); werr != nil {
				return werr
			}
		}
		return nil
	default:
		return errUsage
	}
	if err != nil {
		return err
	}
	cur, err := m.CurrentVersion(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "migrate %s: database version %d\n", action, cur)
	return err
}

// runSeedCatalog 執行 `oneshort seed-catalog`：把執行檔內嵌的 db/catalog/*.json 寫進資料庫。
// 冪等，部署流程在 migrate up 之後每次執行。
func runSeedCatalog(ctx context.Context, cfg config.DBConfig, logger *slog.Logger, stdout io.Writer) error {
	seed, err := catalogdata.Load()
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DBURL, 2, "oneshort-seed-catalog")
	if err != nil {
		return err
	}
	defer pool.Close()
	m := catalog.New(catalog.Deps{Pool: pool, Tx: db.NewRunner(pool, db.Hooks{}), Logger: logger})
	n, err := m.SeedCatalog(ctx, seed)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "seed-catalog: changed job_classes=%d maps=%d raid_targets=%d\n", n.JobClasses, n.Maps, n.RaidTargets)
	return err
}

// seedTxTimeout 是 `oneshort seed` 單一交易的上限。部署時從 CI 連遠端資料庫，往返延遲高，一般請求的 5 秒不夠。
const seedTxTimeout = 60 * time.Second

// runSeed 執行 `oneshort seed`：僅在 local 或 demo 環境冪等寫入示範帳號、角色、公會、隊伍與公告。
func runSeed(ctx context.Context, cfg config.SeedConfig, logger *slog.Logger, stdout io.Writer) error {
	if !cfg.AppEnv.AllowsSeed() {
		return fmt.Errorf("oneshort seed 只允許在 local 或 demo 環境執行，目前為 %s", cfg.AppEnv)
	}
	pool, err := db.Open(ctx, cfg.DBURL, 2, "oneshort-seed")
	if err != nil {
		return err
	}
	defer pool.Close()
	clk := clock.System{}
	parties, err := party.PrepareDemoParties(clk)
	if err != nil {
		return err
	}
	m := identity.NewSeeder(identity.SeederDeps{
		Tx:           db.NewRunnerWithTimeout(pool, db.Hooks{}, seedTxTimeout),
		Clock:        clk,
		Logger:       logger,
		PINPepper:    cfg.PINPepper,
		Guild:        guild.PrepareDemoGuild(clk),
		Parties:      parties,
		Announcement: moderation.PrepareDemoAnnouncement(clk),
	})
	counts, err := m.SeedDemo(ctx, identity.DefaultDemoAccounts())
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "seed: created accounts=%d characters=%d parties=%d guilds=%d announcements=%d\n",
		counts.Accounts, counts.Characters, counts.Parties, counts.Guilds, counts.Announcements)
	return err
}
