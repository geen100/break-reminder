package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
	"github.com/rs/cors"
)

// 設定構造体
type Config struct {
	IntervalMinutes      int    `json:"interval_minutes"`
	WorkStartHour        int    `json:"work_start_hour"`
	WorkEndHour          int    `json:"work_end_hour"`
	EnableWeekendRemind  bool   `json:"enable_weekend_remind"`
	NotificationTitle    string `json:"notification_title"`
	CustomMessage        string `json:"custom_message"`
	LogEnabled           bool   `json:"log_enabled"`
	MaxRemindersPerDay   int    `json:"max_reminders_per_day"`
	ServerPort           int    `json:"server_port"`
}

// 統計情報
type Stats struct {
	TotalReminders    int       `json:"total_reminders"`
	LastReminderTime  time.Time `json:"last_reminder_time"`
	DailyReminders    int       `json:"daily_reminders"`
	LastResetDate     string    `json:"last_reset_date"`
	WorkSessionStart  time.Time `json:"work_session_start"`
	WorkTimeMinutes   int       `json:"work_time_minutes"`
	IsRunning         bool      `json:"is_running"`
}

// WebSocket メッセージ
type WSMessage struct {
	Type string      `json:"type"`
	Data interface{} `json:"data"`
}

// API レスポンス
type APIResponse struct {
	Success bool        `json:"success"`
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
}

type NotificationSender interface {
	SendNotification(title, message string) error
}

type MacNotificationSender struct{}

func (m MacNotificationSender) SendNotification(title, message string) error {
	cmd := exec.Command("osascript", "-e", 
		fmt.Sprintf(`display notification "%s" with title "%s" sound name "Glass"`, 
			message, title))
	return cmd.Run()
}

type BreakReminderApp struct {
	config      *Config
	stats       *Stats
	resetChan   chan bool
	stopChan    chan bool
	sender      NotificationSender
	configPath  string
	statsPath   string
	logFile     *os.File
	clients     map[*websocket.Conn]bool
	broadcast   chan WSMessage
	upgrader    websocket.Upgrader
	lastReminderCheck time.Time
}

func NewBreakReminderApp() *BreakReminderApp {
	homeDir, _ := os.UserHomeDir()
	configDir := filepath.Join(homeDir, ".break-reminder")
	os.MkdirAll(configDir, 0755)

	app := &BreakReminderApp{
		resetChan:  make(chan bool),
		stopChan:   make(chan bool),
		sender:     MacNotificationSender{},
		configPath: filepath.Join(configDir, "config.json"),
		statsPath:  filepath.Join(configDir, "stats.json"),
		clients:    make(map[*websocket.Conn]bool),
		broadcast:  make(chan WSMessage),
		upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool { return true },
		},
	}

	app.loadConfig()
	app.loadStats()
	app.setupLogging()

	return app
}

func (app *BreakReminderApp) loadConfig() {
	app.config = &Config{
		IntervalMinutes:     60,
		WorkStartHour:       9,
		WorkEndHour:         18,
		EnableWeekendRemind: false,
		NotificationTitle:   "休憩リマインダー",
		CustomMessage:       "",
		LogEnabled:          true,
		MaxRemindersPerDay:  8,
		ServerPort:          8080,
	}

	if data, err := os.ReadFile(app.configPath); err == nil {
		json.Unmarshal(data, app.config)
	} else {
		app.saveConfig()
	}
}

func (app *BreakReminderApp) saveConfig() {
	data, _ := json.MarshalIndent(app.config, "", "  ")
	os.WriteFile(app.configPath, data, 0644)
}

func (app *BreakReminderApp) loadStats() {
	app.stats = &Stats{
		WorkSessionStart: time.Now(),
		IsRunning:        true,
	}

	if data, err := os.ReadFile(app.statsPath); err == nil {
		json.Unmarshal(data, app.stats)
		
		today := time.Now().Format("2006-01-02")
		if app.stats.LastResetDate != today {
			app.stats.DailyReminders = 0
			app.stats.LastResetDate = today
		}
	}
}

func (app *BreakReminderApp) saveStats() {
	data, _ := json.MarshalIndent(app.stats, "", "  ")
	os.WriteFile(app.statsPath, data, 0644)
}

func (app *BreakReminderApp) setupLogging() {
	if !app.config.LogEnabled {
		return
	}

	homeDir, _ := os.UserHomeDir()
	logDir := filepath.Join(homeDir, ".break-reminder")
	logPath := filepath.Join(logDir, "app.log")

	var err error
	app.logFile, err = os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		fmt.Printf("ログファイルの作成に失敗: %v\n", err)
		return
	}

	log.SetOutput(app.logFile)
	log.SetFlags(log.LstdFlags | log.Lshortfile)
}

func (app *BreakReminderApp) log(message string) {
	if app.config.LogEnabled {
		log.Println(message)
		fmt.Println("[LOG]", message)
	}
}

func (app *BreakReminderApp) isWorkingHours() bool {
	now := time.Now()
	hour := now.Hour()
	weekday := now.Weekday()

	if !app.config.EnableWeekendRemind && (weekday == time.Saturday || weekday == time.Sunday) {
		return false
	}

	return hour >= app.config.WorkStartHour && hour < app.config.WorkEndHour
}

// WebSocket ハンドラー
func (app *BreakReminderApp) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := app.upgrader.Upgrade(w, r, nil)
	if err != nil {
		app.log(fmt.Sprintf("WebSocket upgrade error: %v", err))
		return
	}
	defer conn.Close()

	app.clients[conn] = true
	app.log("WebSocket client connected")

	// 初期状態を送信
	app.sendToClient(conn, WSMessage{
		Type: "initial_state",
		Data: map[string]interface{}{
			"config": app.config,
			"stats":  app.stats,
		},
	})

	// クライアントからのメッセージを処理
	for {
		var msg WSMessage
		err := conn.ReadJSON(&msg)
		if err != nil {
			delete(app.clients, conn)
			app.log("WebSocket client disconnected")
			break
		}

		app.handleWSMessage(conn, msg)
	}
}

func (app *BreakReminderApp) sendToClient(conn *websocket.Conn, msg WSMessage) {
	err := conn.WriteJSON(msg)
	if err != nil {
		delete(app.clients, conn)
		conn.Close()
	}
}

func (app *BreakReminderApp) broadcastToClients(msg WSMessage) {
	for conn := range app.clients {
		app.sendToClient(conn, msg)
	}
}

func (app *BreakReminderApp) handleWSMessage(conn *websocket.Conn, msg WSMessage) {
	switch msg.Type {
	case "get_status":
		app.sendToClient(conn, WSMessage{
			Type: "status_update",
			Data: map[string]interface{}{
				"config": app.config,
				"stats":  app.stats,
			},
		})
	case "manual_break":
		app.sendReminder(0)
	case "toggle_timer":
		app.stats.IsRunning = !app.stats.IsRunning
		app.saveStats()
		app.broadcastToClients(WSMessage{
			Type: "timer_toggled",
			Data: map[string]interface{}{
				"is_running": app.stats.IsRunning,
			},
		})
		app.log(fmt.Sprintf("Timer toggled: %v", app.stats.IsRunning))
	case "reset_session":
		app.resetSession()
	}
}

// HTTP API ハンドラー
func (app *BreakReminderApp) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(APIResponse{
		Success: true,
		Data:    app.config,
	})
}

func (app *BreakReminderApp) handleUpdateConfig(w http.ResponseWriter, r *http.Request) {
	var newConfig Config
	if err := json.NewDecoder(r.Body).Decode(&newConfig); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(APIResponse{
			Success: false,
			Message: "Invalid JSON",
		})
		return
	}

	// サーバーポートは変更されないように保持
	newConfig.ServerPort = app.config.ServerPort
	app.config = &newConfig
	app.saveConfig()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(APIResponse{
		Success: true,
		Message: "Configuration updated",
	})

	// 全クライアントに設定更新を通知
	app.broadcastToClients(WSMessage{
		Type: "config_updated",
		Data: app.config,
	})

	app.log("Configuration updated via API")
}

func (app *BreakReminderApp) handleGetStats(w http.ResponseWriter, r *http.Request) {
	// 作業時間を更新
	if app.stats.IsRunning {
		duration := time.Since(app.stats.WorkSessionStart)
		app.stats.WorkTimeMinutes = int(duration.Minutes())
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(APIResponse{
		Success: true,
		Data:    app.stats,
	})
}

func (app *BreakReminderApp) handleResetStats(w http.ResponseWriter, r *http.Request) {
	app.stats.TotalReminders = 0
	app.stats.DailyReminders = 0
	app.resetSession()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(APIResponse{
		Success: true,
		Message: "Statistics reset",
	})

	app.broadcastToClients(WSMessage{
		Type: "stats_reset",
		Data: app.stats,
	})

	app.log("Statistics reset via API")
}

func (app *BreakReminderApp) handleManualBreak(w http.ResponseWriter, r *http.Request) {
	app.sendReminder(0)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(APIResponse{
		Success: true,
		Message: "Manual break reminder sent",
	})
}

func (app *BreakReminderApp) resetSession() {
	app.stats.WorkSessionStart = time.Now()
	app.stats.WorkTimeMinutes = 0
	app.saveStats()

	app.broadcastToClients(WSMessage{
		Type: "session_reset",
		Data: app.stats,
	})

	app.log("Session reset")
}

func (app *BreakReminderApp) startTimer() {
	ticker := time.NewTicker(1 * time.Minute) // 1分毎にチェック
	defer ticker.Stop()

	app.log("タイマー開始")
	app.lastReminderCheck = time.Now()

	for {
		select {
		case <-ticker.C:
			now := time.Now()

			// 作業時間を更新
			if app.stats.IsRunning {
				duration := now.Sub(app.stats.WorkSessionStart)
				app.stats.WorkTimeMinutes = int(duration.Minutes())
			}

			// リマインダーチェック
			if app.stats.IsRunning && app.isWorkingHours() {
				timeSinceLastCheck := now.Sub(app.lastReminderCheck)
				intervalDuration := time.Duration(app.config.IntervalMinutes) * time.Minute

				if timeSinceLastCheck >= intervalDuration {
					if app.stats.DailyReminders < app.config.MaxRemindersPerDay {
						reminderCount := app.stats.DailyReminders + 1
						app.sendReminder(reminderCount)
						app.lastReminderCheck = now
					} else {
						app.log("Daily reminder limit reached")
					}
				}
			}

			// クライアントに状態更新を送信（5分毎）
			if now.Minute()%5 == 0 {
				app.broadcastToClients(WSMessage{
					Type: "status_update",
					Data: map[string]interface{}{
						"config": app.config,
						"stats":  app.stats,
					},
				})
			}

		case <-app.resetChan:
			app.log("スリープ解除検出 - タイマーリセット")
			app.stats.WorkSessionStart = time.Now()
			app.stats.WorkTimeMinutes = 0
			app.lastReminderCheck = time.Now()
			app.saveStats()

			app.broadcastToClients(WSMessage{
				Type: "session_reset",
				Data: app.stats,
			})

		case <-app.stopChan:
			app.log("タイマー停止")
			return
		}
	}
}

func (app *BreakReminderApp) sendReminder(count int) {
	now := time.Now()
	workDuration := time.Since(app.stats.WorkSessionStart)
	
	var message string
	if app.config.CustomMessage != "" {
		message = app.config.CustomMessage
	} else {
		message = fmt.Sprintf("連続作業時間: %.0f分\n%d回目のリマインダーです。\n少し休憩してリフレッシュしましょう！", 
			workDuration.Minutes(), count)
	}

	err := app.sender.SendNotification(app.config.NotificationTitle, message)
	if err != nil {
		app.log(fmt.Sprintf("通知送信エラー: %v", err))
		return
	}

	// 統計更新
	app.stats.TotalReminders++
	app.stats.DailyReminders++
	app.stats.LastReminderTime = now
	app.stats.LastResetDate = now.Format("2006-01-02")
	app.saveStats()

	app.log(fmt.Sprintf("リマインダー送信 (今日: %d回)", app.stats.DailyReminders))

	// クライアントに通知
	app.broadcastToClients(WSMessage{
		Type: "reminder_sent",
		Data: map[string]interface{}{
			"count":   count,
			"message": message,
			"stats":   app.stats,
		},
	})
}

func (app *BreakReminderApp) monitorSleepWake() {
	app.log("Sleep/Wake monitoring started")
	
	cmd := exec.Command("pmset", "-g", "log")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		app.log(fmt.Sprintf("pmsetコマンド実行失敗: %v", err))
		return
	}

	if err := cmd.Start(); err != nil {
		app.log(fmt.Sprintf("pmsetコマンド開始失敗: %v", err))
		return
	}

	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "Wake from") {
			select {
			case app.resetChan <- true:
			default:
			}
		}
	}

	if err := scanner.Err(); err != nil {
		app.log(fmt.Sprintf("pmsetログ読み取りエラー: %v", err))
	}
}

func (app *BreakReminderApp) setupRoutes() http.Handler {
	r := mux.NewRouter()

	// WebSocket
	r.HandleFunc("/ws", app.handleWebSocket)

	// API エンドポイント
	api := r.PathPrefix("/api").Subrouter()
	api.HandleFunc("/config", app.handleGetConfig).Methods("GET")
	api.HandleFunc("/config", app.handleUpdateConfig).Methods("PUT")
	api.HandleFunc("/stats", app.handleGetStats).Methods("GET")
	api.HandleFunc("/stats/reset", app.handleResetStats).Methods("POST")
	api.HandleFunc("/break", app.handleManualBreak).Methods("POST")

	// CORS設定
	c := cors.New(cors.Options{
		AllowedOrigins: []string{"http://localhost:3000", "http://127.0.0.1:3000"},
		AllowedMethods: []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"*"},
		AllowCredentials: true,
	})

	return c.Handler(r)
}

func (app *BreakReminderApp) stop() {
	close(app.stopChan)
	if app.logFile != nil {
		app.logFile.Close()
	}
	fmt.Println("アプリケーションを終了します")
}

func (app *BreakReminderApp) run() {
	// シグナルハンドリング
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)

	// バックグラウンドタスク開始
	go app.startTimer()
	go app.monitorSleepWake()

	// WebSocketブロードキャスト処理
	go func() {
		for {
			select {
			case msg := <-app.broadcast:
				app.broadcastToClients(msg)
			case <-app.stopChan:
				return
			}
		}
	}()

	// HTTPサーバー開始
	handler := app.setupRoutes()
	server := &http.Server{
		Addr:    ":" + strconv.Itoa(app.config.ServerPort),
		Handler: handler,
	}

	go func() {
		fmt.Printf("🚀 休憩リマインダー API サーバー開始\n")
		fmt.Printf("📡 ポート: %d\n", app.config.ServerPort)
		fmt.Printf("🔗 WebSocket: ws://localhost:%d/ws\n", app.config.ServerPort)
		fmt.Printf("🌐 API: http://localhost:%d/api\n", app.config.ServerPort)
		fmt.Printf("📊 設定ファイル: %s\n", app.configPath)
		fmt.Printf("📈 統計ファイル: %s\n", app.statsPath)
		fmt.Println("Ctrl+C で終了")
		fmt.Println()
		
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			app.log(fmt.Sprintf("サーバーエラー: %v", err))
		}
	}()

	// 終了シグナル待機
	<-sigChan
	fmt.Println("\n🛑 シャットダウンシグナルを受信しました...")
	
	app.stop()
	server.Close()
}

func main() {
	fmt.Println("=== 休憩リマインダー バックエンド ===")
	
	app := NewBreakReminderApp()
	app.run()
}