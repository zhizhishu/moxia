package conf

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/viper"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

type Server struct {
	Host string `mapstructure:"host"`
	Port int    `mapstructure:"port"`
}

type Log struct {
	Level string `mapstructure:"level"`
}

type Database struct {
	Type string `mapstructure:"type"`
	Path string `mapstructure:"path"`
}

type Config struct {
	Server   Server   `mapstructure:"server"`
	Log      Log      `mapstructure:"log"`
	Database Database `mapstructure:"database"`
}

var AppConfig Config

// Load 的层次是固定的：默认值 → 配置文件 → 环境变量。
//
// 环境变量这一层**不再交给 viper 的 SetEnvPrefix/AutomaticEnv**：那套只认一个前缀，
// 而本项目要同时认 MOXIA_（主名）和 OCTOPUS_（旧名）并且区分「显式空值」，只能走
// conf.LookupEnv 的统一口径。viper 在这里只负责默认值与配置文件，语义不变。
func Load(path string) error {
	if path != "" {
		viper.SetConfigFile(path)
	} else {
		viper.SetConfigName("config")
		viper.SetConfigType("json")
		viper.AddConfigPath("data")
	}

	setDefaults()

	if err := viper.ReadInConfig(); err == nil {
		log.Infof("Using config file: %s", viper.ConfigFileUsed())
	} else {
		if _, ok := err.(viper.ConfigFileNotFoundError); ok {
			log.Infof("Config file not found, creating default config")
			if err := os.MkdirAll("data", 0755); err != nil {
				log.Errorf("Failed to create data directory: %v", err)
			}
			if err := viper.SafeWriteConfigAs("data/config.json"); err != nil {
				log.Errorf("Failed to create default config: %v", err)
			}
		} else {
			return fmt.Errorf("error reading config file: %w", err)
		}
	}

	if err := viper.Unmarshal(&AppConfig); err != nil {
		return fmt.Errorf("unable to decode config into struct: %w", err)
	}
	applyResolvedConfig()
	return nil
}

func setDefaults() {
	viper.SetDefault("server.host", "0.0.0.0")
	viper.SetDefault("server.port", 8080)
	viper.SetDefault("database.type", "sqlite")
	viper.SetDefault("database.path", "data/data.db")
	viper.SetDefault("log.level", "info")
}

func applyResolvedConfig() {
	AppConfig.Server.Host = viper.GetString("server.host")
	AppConfig.Server.Port = viper.GetInt("server.port")
	AppConfig.Database.Type = viper.GetString("database.type")
	AppConfig.Database.Path = viper.GetString("database.path")
	AppConfig.Log.Level = viper.GetString("log.level")
	applyEnvConfigOverrides()
}

// applyEnvConfigOverrides 是「配置文件之上」的环境变量层：MOXIA_<SUFFIX> 主名，
// OCTOPUS_<SUFFIX> 旧名兜底（见 env.go 的三条规矩）。
//
// 空值语义与改造前逐字一致：变量存在但值是空串时等同于没设置，继续沿用配置文件 /
// 默认值。只有「MOXIA_ 出现（含空串）就不再看旧名」这一条是新增的、刻意的行为。
func applyEnvConfigOverrides() {
	if value, ok := LookupEnv("SERVER_HOST"); ok && strings.TrimSpace(value) != "" {
		AppConfig.Server.Host = value
	}
	if value, ok := LookupEnv("SERVER_PORT"); ok {
		if port, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && port > 0 && port <= 65535 {
			AppConfig.Server.Port = port
		}
	}
	if value, ok := LookupEnv("DATABASE_TYPE"); ok && strings.TrimSpace(value) != "" {
		AppConfig.Database.Type = value
	}
	if value, ok := LookupEnv("DATABASE_PATH"); ok && strings.TrimSpace(value) != "" {
		AppConfig.Database.Path = value
	}
	if value, ok := LookupEnv("LOG_LEVEL"); ok && strings.TrimSpace(value) != "" {
		AppConfig.Log.Level = value
	}
}
