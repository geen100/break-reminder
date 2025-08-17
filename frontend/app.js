// 設定
const API_BASE_URL = 'http://localhost:8080';
const WS_URL = 'ws://localhost:8080/ws';

// グローバル状態
let ws;
let appState = {
    config: {},
    stats: {}
};
let reconnectAttempts = 0;
const MAX_RECONNECT_ATTEMPTS = 5;

// WebSocket接続
function connectWebSocket() {
    try {
        ws = new WebSocket(WS_URL);
        
        ws.onopen = function() {
            updateConnectionStatus(true);
            reconnectAttempts = 0;
            console.log('WebSocket connected');
        };
        
        ws.onmessage = function(event) {
            try {
                const msg = JSON.parse(event.data);
                handleWebSocketMessage(msg);
            } catch (error) {
                console.error('Error parsing WebSocket message:', error);
            }
        };
        
        ws.onclose = function() {
            updateConnectionStatus(false);
            console.log('WebSocket disconnected');
            
            // 再接続を試行（指数バックオフ）
            if (reconnectAttempts < MAX_RECONNECT_ATTEMPTS) {
                const delay = Math.pow(2, reconnectAttempts) * 1000; // 1秒, 2秒, 4秒, 8秒, 16秒
                setTimeout(() => {
                    reconnectAttempts++;
                    console.log(`Reconnecting... attempt ${reconnectAttempts}`);
                    connectWebSocket();
                }, delay);
            }
        };
        
        ws.onerror = function(error) {
            console.error('WebSocket error:', error);
            updateConnectionStatus(false);
        };
    } catch (error) {
        console.error('Failed to create WebSocket connection:', error);
        updateConnectionStatus(false);
    }
}

// WebSocketメッセージ処理
function handleWebSocketMessage(msg) {
    console.log('Received:', msg);
    
    switch(msg.type) {
        case 'initial_state':
        case 'status_update':
            if (msg.data.config) {
                appState.config = msg.data.config;
                loadSettingsFromServer();
            }
            if (msg.data.stats) {
                appState.stats = msg.data.stats;
                updateDisplay();
            }
            break;
            
        case 'config_updated':
            appState.config = msg.data;
            loadSettingsFromServer();
            showNotification('設定が更新されました');
            break;
            
        case 'reminder_sent':
            if (msg.data.stats) {
                appState.stats = msg.data.stats;
                updateDisplay();
            }
            showNotification('休憩リマインダーを送信しました');
            break;
            
        case 'timer_toggled':
            appState.stats.is_running = msg.data.is_running;
            updateDisplay();
            showNotification(msg.data.is_running ? 'タイマーを開始しました' : 'タイマーを停止しました');
            break;
            
        case 'session_reset':
            appState.stats = msg.data;
            updateDisplay();
            showNotification('セッションをリセットしました');
            break;
            
        case 'stats_reset':
            appState.stats = msg.data;
            updateDisplay();
            showNotification('統計をリセットしました');
            break;
    }
}

// 接続状態表示更新
function updateConnectionStatus(connected) {
    const status = document.getElementById('connectionStatus');
    if (connected) {
        status.textContent = '🟢 接続済み';
        status.className = 'connection-status connected';
    } else {
        status.textContent = '🔴 切断中';
        status.className = 'connection-status disconnected';
    }
}

// サーバーから設定を読み込み
function loadSettingsFromServer() {
    if (!appState.config) return;
    
    document.getElementById('interval').value = appState.config.interval_minutes || 60;
    document.getElementById('workStart').value = 
        String(appState.config.work_start_hour || 9).padStart(2, '0') + ':00';
    document.getElementById('workEnd').value = 
        String(appState.config.work_end_hour || 18).padStart(2, '0') + ':00';
    document.getElementById('weekendRemind').checked = appState.config.enable_weekend_remind || false;
    document.getElementById('maxDaily').value = appState.config.max_reminders_per_day || 8;
    document.getElementById('customMessage').value = appState.config.custom_message || '';
}

// 表示更新
function updateDisplay() {
    if (!appState.stats) return;
    
    // ステータス
    const statusDot = document.getElementById('statusDot');
    const statusText = document.getElementById('statusText');
    
    if (appState.stats.is_running) {
        statusDot.className = 'status-dot active';
        statusText.textContent = 'アクティブ';
    } else {
        statusDot.className = 'status-dot inactive';
        statusText.textContent = '一時停止中';
    }

    // 統計
    document.getElementById('todayReminders').textContent = appState.stats.daily_reminders || 0;
    document.getElementById('totalReminders').textContent = appState.stats.total_reminders || 0;
    
    // 作業時間
    const workMinutes = appState.stats.work_time_minutes || 0;
    const hours = Math.floor(workMinutes / 60);
    const minutes = workMinutes % 60;
    document.getElementById('workTime').textContent = 
        hours.toString().padStart(2, '0') + ':' + minutes.toString().padStart(2, '0');

    // 次のリマインダー時間
    if (appState.config.interval_minutes) {
        const nextTime = new Date(Date.now() + appState.config.interval_minutes * 60000);
        document.getElementById('nextReminder').textContent = 
            nextTime.toLocaleTimeString('ja-JP', {hour: '2-digit', minute: '2-digit'});
    }

    // セッション情報
    if (appState.stats.work_session_start) {
        const sessionStart = new Date(appState.stats.work_session_start);
        document.getElementById('sessionStart').textContent = 
            sessionStart.toLocaleTimeString('ja-JP', {hour: '2-digit', minute: '2-digit'});
        
        const sessionDuration = Math.floor((Date.now() - sessionStart.getTime()) / (1000 * 60));
        const sessionHours = Math.floor(sessionDuration / 60);
        const sessionMins = sessionDuration % 60;
        document.getElementById('sessionDuration').textContent = 
            sessionHours + '時間' + sessionMins + '分';

        // プログレスバー（8時間を100%とする）
        const progressPercent = Math.min((sessionHours / 8) * 100, 100);
        document.getElementById('sessionProgress').style.width = progressPercent + '%';
    }

    // 勤務時間チェック
    const now = new Date();
    const hour = now.getHours();
    const isWorking = hour >= (appState.config.work_start_hour || 9) && 
                    hour < (appState.config.work_end_hour || 18);
    document.getElementById('workingHours').textContent = isWorking ? '勤務中' : '勤務時間外';

    // トグルボタン更新
    const toggleBtn = document.getElementById('toggleBtn');
    if (appState.stats.is_running) {
        toggleBtn.innerHTML = '⏸️ 一時停止';
    } else {
        toggleBtn.innerHTML = '▶️ 開始';
    }
}

// API呼び出しヘルパー
async function apiCall(endpoint, options = {}) {
    try {
        const response = await fetch(API_BASE_URL + endpoint, {
            headers: {
                'Content-Type': 'application/json',
                ...options.headers
            },
            ...options
        });
        
        if (!response.ok) {
            throw new Error(`HTTP error! status: ${response.status}`);
        }
        
        return await response.json();
    } catch (error) {
        console.error('API call failed:', error);
        showNotification('サーバーとの通信に失敗しました', true);
        throw error;
    }
}

// 設定保存
async function saveSettings() {
    const config = {
        interval_minutes: parseInt(document.getElementById('interval').value),
        work_start_hour: parseInt(document.getElementById('workStart').value.split(':')[0]),
        work_end_hour: parseInt(document.getElementById('workEnd').value.split(':')[0]),
        enable_weekend_remind: document.getElementById('weekendRemind').checked,
        max_reminders_per_day: parseInt(document.getElementById('maxDaily').value),
        custom_message: document.getElementById('customMessage').value,
        notification_title: appState.config.notification_title || '休憩リマインダー',
        log_enabled: appState.config.log_enabled !== false
    };

    // バリデーション
    if (config.interval_minutes < 5 || config.interval_minutes > 180) {
        showNotification('間隔は5分から180分の間で設定してください', true);
        return;
    }

    if (config.work_start_hour >= config.work_end_hour) {
        showNotification('勤務終了時間は開始時間より後に設定してください', true);
        return;
    }

    try {
        const result = await apiCall('/api/config', {
            method: 'PUT',
            body: JSON.stringify(config)
        });

        if (result.success) {
            showNotification('設定を保存しました');
        } else {
            showNotification('設定の保存に失敗しました: ' + result.message, true);
        }
    } catch (error) {
        showNotification('設定の保存中にエラーが発生しました', true);
    }
}

// WebSocketメッセージ送信ヘルパー
function sendWebSocketMessage(message) {
    if (ws && ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify(message));
    } else {
        showNotification('サーバーとの接続が切れています', true);
    }
}

// タイマー切り替え
function toggleTimer() {
    sendWebSocketMessage({type: 'toggle_timer'});
}

// セッションリセット
function resetSession() {
    if (confirm('現在のセッションをリセットしますか？')) {
        sendWebSocketMessage({type: 'reset_session'});
    }
}

// 統計リセット
async function resetStats() {
    if (confirm('統計をリセットしますか？この操作は取り消せません。')) {
        try {
            const result = await apiCall('/api/stats/reset', {
                method: 'POST'
            });

            if (result.success) {
                showNotification('統計をリセットしました');
            }
        } catch (error) {
            showNotification('統計のリセットに失敗しました', true);
        }
    }
}

// 手動休憩
function manualBreak() {
    sendWebSocketMessage({type: 'manual_break'});
}

// 通知テスト
async function testNotification() {
    try {
        const result = await apiCall('/api/break', {
            method: 'POST'
        });

        if (result.success) {
            showNotification('テスト通知を送信しました');
        }
    } catch (error) {
        showNotification('テスト通知の送信に失敗しました', true);
    }
}

// UI通知表示
function showNotification(message, isError = false) {
    const notification = document.getElementById('notification');
    const content = document.getElementById('notificationContent');
    
    content.textContent = message;
    notification.className = 'notification show' + (isError ? ' error' : '');
    
    setTimeout(() => {
        notification.className = 'notification';
    }, 4000);
}

// 定期的な状態更新要求
function requestStatusUpdate() {
    sendWebSocketMessage({type: 'get_status'});
}

// 初期データ読み込み
async function loadInitialData() {
    try {
        // 設定を読み込み
        const configResult = await apiCall('/api/config');
        if (configResult.success) {
            appState.config = configResult.data;
            loadSettingsFromServer();
        }

        // 統計を読み込み
        const statsResult = await apiCall('/api/stats');
        if (statsResult.success) {
            appState.stats = statsResult.data;
            updateDisplay();
        }
    } catch (error) {
        console.error('Failed to load initial data:', error);
    }
}

// 初期化
function init() {
    console.log('Initializing Break Reminder UI...');
    
    // 初期データ読み込み
    loadInitialData();
    
    // WebSocket接続
    connectWebSocket();
    
    // 定期的な状態更新（30秒毎）
    setInterval(requestStatusUpdate, 30000);
    
    // ページ表示更新（1秒毎）
    setInterval(() => {
        // セッション時間の表示を更新
        if (appState.stats && appState.stats.work_session_start) {
            const sessionStart = new Date(appState.stats.work_session_start);
            const sessionDuration = Math.floor((Date.now() - sessionStart.getTime()) / (1000 * 60));
            const sessionHours = Math.floor(sessionDuration / 60);
            const sessionMins = sessionDuration % 60;
            document.getElementById('sessionDuration').textContent = 
                sessionHours + '時間' + sessionMins + '分';
        }
    }, 1000);
    
    console.log('Break Reminder UI initialized');
}

// エラーハンドリング
window.onerror = function(msg, url, lineNo, columnNo, error) {
    console.error('JavaScript Error:', {
        message: msg,
        source: url,
        line: lineNo,
        column: columnNo,
        error: error
    });
    showNotification('アプリケーションでエラーが発生しました', true);
    return false;
};

// ページロード時に初期化
document.addEventListener('DOMContentLoaded', init);

// ページ離脱時の処理
window.addEventListener('beforeunload', function() {
    if (ws) {
        ws.close();
    }
});