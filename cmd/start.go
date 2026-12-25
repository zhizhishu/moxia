package cmd

import (
	"context"

	"github.com/spf13/cobra"
	"github.com/zhizhishu/moxia/internal/conf"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/jobs"
	"github.com/zhizhishu/moxia/internal/jobs/circuit_probe"
	"github.com/zhizhishu/moxia/internal/jobs/creative_audit"
	"github.com/zhizhishu/moxia/internal/jobs/model_audit"
	"github.com/zhizhishu/moxia/internal/logimage"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/server"
	"github.com/zhizhishu/moxia/internal/server/handlers"
	"github.com/zhizhishu/moxia/internal/task"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/shutdown"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var cfgFile string

var startCmd = &cobra.Command{
	Use:   "start",
	Short: "Start " + conf.BRAND_NAME,
	PreRun: func(cmd *cobra.Command, args []string) {
		conf.PrintBanner()
		conf.Load(cfgFile)
		log.SetLevel(conf.AppConfig.Log.Level)
	},
	Run: func(cmd *cobra.Command, args []string) {
		shutdown.Init(log.Logger)

		// 🔴 启动失败必须**退出进程**，不能 return。
		//
		// 这里曾经是用 defer 挂 Listen() + 四处裸 return。Listen() 会阻塞在
		// `sig := <-quit` 等信号，只有在收到信号时才 os.Exit(0)——所以任何一步
		// 初始化失败，进程既不服务也不退出：PID 常驻、容器/ systemd 看着"活着"，
		// Restart=on-failure 也永远不会被触发（进程没退出）。值班人看到"起来了
		// 但全站 502"，重启无数次都无效，只能手动 kill。
		//
		// 致命错误的正确姿势是 fail fast：打日志 + 非零退出，让编排层接管。
		fatal := func(what string, err error) {
			log.Errorf("%s: %v", what, err)
			shutdown.Shutdown() // 跑已注册的清理函数（此时通常还没注册什么）
			os.Exit(1)
		}

		if err := db.InitDB(conf.AppConfig.Database.Type, conf.AppConfig.Database.Path, conf.IsDebug()); err != nil {
			fatal("database init error", err)
		}
		shutdown.Register(db.Close)

		if err := op.UserInit(); err != nil {
			fatal("user init error", err)
		}

		if err := op.InitCache(); err != nil {
			fatal("cache init error", err)
		}
		shutdown.Register(op.SaveCache)

		// 熔断/规则冷却状态落盘：启动时恢复，之后每 30s 与退出时各存一次，重启不再把
		// 已知坏的 key/模型 立刻放回流量里。
		checkpointStop := make(chan struct{})
		saveCircuits := balancer.StartCheckpointLoop(circuitCheckpointPath(), 30*time.Second, checkpointStop)
		shutdown.Register(func() error {
			close(checkpointStop)
			return saveCircuits()
		})

		// 日志模式（普通 = warn / 调试 = debug）：设置读出来之后立刻应用，并在后台
		// 盯着调试模式的自动关闭时间。
		op.LogModeApply()
		op.LogModeStartWatcher()

		// Bind the HTTP probe enqueue path and the background lane to the same
		// service before accepting requests. Audit priority is a narrow callback;
		// the circuit worker never queries audit tables itself.
		probeJobs := circuit_probe.DefaultService()
		probeJobs.SetAuditPending(model_audit.Pending)
		creativeJobs := creative_audit.New(model_audit.AcquireSlot)
		handlers.SetCreativeRuntimeController(creativeJobs)
		backgroundJobs := jobs.New(
			jobs.Job{Name: "model-audit-queue", Run: model_audit.Run},
			jobs.Job{Name: "model-audit-creative", Run: func(ctx context.Context) {
				if err := creativeJobs.Run(ctx); err != nil {
					log.Errorf("creative audit worker stopped: %v", err)
				}
			}},
			jobs.Job{Name: "circuit-probe-worker", Run: func(ctx context.Context) {
				if err := probeJobs.Run(ctx); err != nil {
					log.Errorf("circuit probe worker stopped: %v", err)
				}
			}},
		)

		if err := server.Start(); err != nil {
			fatal("server start error", err)
		}
		// 异步归档附件 worker 的退出排空必须有期限；绝不调用无超时的 WaitIdle。
		// Registered BEFORE server.Close: shutdown runs LIFO, so HTTP stops accepting
		// new requests first, then the bounded drain runs, then caches/DB close.
		shutdown.Register(func() error {
			drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := logimage.ShutdownAttachments(drainCtx); err != nil {
				log.Warnf("archive attachment drain timed out or failed: %v", err)
			}
			return nil
		})
		shutdown.Register(server.Close)

		task.Init()
		go task.RUN()

		// One explicit owner replaces handler-hidden Background goroutines.
		// Shutdown callbacks are LIFO: cancel/join workers before closing the
		// server, saving caches/checkpoints, and finally closing the database.
		backgroundJobs.Start(cmd.Context())
		shutdown.Register(func() error {
			backgroundJobs.Stop()
			return nil
		})

		// 全部初始化成功，现在才进入阻塞等待退出信号。
		shutdown.Listen()
	},
}

func init() {
	startCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default is ./data/config.json)")
	rootCmd.AddCommand(startCmd)
}

// circuitCheckpointPath keeps the breaker checkpoint next to the SQLite database (the
// mounted data directory), or under ./data for other database types.
func circuitCheckpointPath() string {
	dir := "data"
	if strings.EqualFold(conf.AppConfig.Database.Type, "sqlite") && conf.AppConfig.Database.Path != "" {
		dir = filepath.Dir(conf.AppConfig.Database.Path)
	}
	return filepath.Join(dir, "circuit_state.json")
}
