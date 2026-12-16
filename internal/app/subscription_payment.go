package app

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

const subscriptionPaymentFile = "subscription-payments.json"

const (
	paymentMaxOrders              = 500
	paymentMaxWebhookEvents       = 200
	paymentWebhookReplayWindowSec = 300
	paymentWebhookBodyLimit       = 1 << 20
	paymentClaimNoteLimit         = 200
)

type paymentSKU struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Description  string   `json:"description,omitempty"`
	Enabled      bool     `json:"enabled"`
	PriceFen     int64    `json:"priceFen"`
	Action       string   `json:"action"`
	AddTrafficGB float64  `json:"addTrafficGB,omitempty"`
	ExtendDays   int      `json:"extendDays,omitempty"`
	PlanIDs      []string `json:"planIds,omitempty"`
}

type paymentRedroidTemplate struct {
	NASHost           string `json:"nasHost,omitempty"`
	ContainerName     string `json:"containerName,omitempty"`
	AndroidImage      string `json:"androidImage,omitempty"`
	ListenerApp       string `json:"listenerApp,omitempty"`
	PublicWebhookBase string `json:"publicWebhookBase,omitempty"`
	AutoStart         bool   `json:"autoStart"`
}

type paymentConfig struct {
	Enabled             bool                   `json:"enabled"`
	ListenerMode        string                 `json:"listenerMode"`
	WebhookSecret       string                 `json:"webhookSecret"`
	OrderTTLSeconds     int                    `json:"orderTTLSeconds"`
	MaxOffsetFen        int64                  `json:"maxOffsetFen"`
	AllowManualClaim    bool                   `json:"allowManualClaim"`
	HeartbeatTimeoutSec int                    `json:"heartbeatTimeoutSec"`
	AlipayEnabled       bool                   `json:"alipayEnabled"`
	AlipayQRContent     string                 `json:"alipayQRContent,omitempty"`
	AlipayQRImage       string                 `json:"alipayQRImage,omitempty"`
	WechatEnabled       bool                   `json:"wechatEnabled"`
	WechatQRContent     string                 `json:"wechatQRContent,omitempty"`
	WechatQRImage       string                 `json:"wechatQRImage,omitempty"`
	NoticeText          string                 `json:"noticeText,omitempty"`
	Redroid             paymentRedroidTemplate `json:"redroid"`
	SKUs                []paymentSKU           `json:"skus"`
}

type paymentListenerStatus struct {
	LastHeartbeatAt string `json:"lastHeartbeatAt,omitempty"`
	DeviceName      string `json:"deviceName,omitempty"`
	AppVersion      string `json:"appVersion,omitempty"`
	LastIP          string `json:"lastIP,omitempty"`
	Online          bool   `json:"online"`
}

type paymentOrder struct {
	ID                  string  `json:"id"`
	OrderNo             string  `json:"orderNo"`
	PlanID              string  `json:"planId"`
	PlanName            string  `json:"planName"`
	SKUID               string  `json:"skuId"`
	SKUName             string  `json:"skuName"`
	Action              string  `json:"action"`
	AddTrafficGB        float64 `json:"addTrafficGB,omitempty"`
	ExtendDays          int     `json:"extendDays,omitempty"`
	Channel             string  `json:"channel"`
	OriginalFen         int64   `json:"originalFen"`
	PayableFen          int64   `json:"payableFen"`
	ConfirmCode         string  `json:"confirmCode"`
	Status              string  `json:"status"`
	CreatedAt           string  `json:"createdAt"`
	ExpiresAt           string  `json:"expiresAt"`
	PaidAt              string  `json:"paidAt,omitempty"`
	FulfilledAt         string  `json:"fulfilledAt,omitempty"`
	ExternalFingerprint string  `json:"externalFingerprint,omitempty"`
	FulfillmentSummary  string  `json:"fulfillmentSummary,omitempty"`
	Note                string  `json:"note,omitempty"`
}

type paymentWebhookEvent struct {
	ID          string `json:"id"`
	ReceivedAt  string `json:"receivedAt"`
	Channel     string `json:"channel"`
	AmountFen   int64  `json:"amountFen"`
	Fingerprint string `json:"fingerprint"`
	MatchedID   string `json:"matchedOrderId,omitempty"`
	Status      string `json:"status"`
	Detail      string `json:"detail,omitempty"`
}

type paymentStore struct {
	Config        paymentConfig         `json:"config"`
	Listener      paymentListenerStatus `json:"listener"`
	Orders        []paymentOrder        `json:"orders"`
	WebhookEvents []paymentWebhookEvent `json:"webhookEvents"`
}

type paymentChannelAvailability struct {
	Alipay bool `json:"alipay"`
	Wechat bool `json:"wechat"`
}

type paymentSKUPublicView struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Description  string  `json:"description,omitempty"`
	Enabled      bool    `json:"enabled"`
	PriceFen     int64   `json:"priceFen"`
	Action       string  `json:"action"`
	AddTrafficGB float64 `json:"addTrafficGB,omitempty"`
	ExtendDays   int     `json:"extendDays,omitempty"`
}

type paymentOrderPublicView struct {
	ID                 string  `json:"id"`
	OrderNo            string  `json:"orderNo"`
	SKUID              string  `json:"skuId"`
	SKUName            string  `json:"skuName"`
	Action             string  `json:"action"`
	AddTrafficGB       float64 `json:"addTrafficGB,omitempty"`
	ExtendDays         int     `json:"extendDays,omitempty"`
	Channel            string  `json:"channel"`
	OriginalFen        int64   `json:"originalFen"`
	PayableFen         int64   `json:"payableFen"`
	ConfirmCode        string  `json:"confirmCode"`
	Status             string  `json:"status"`
	CreatedAt          string  `json:"createdAt"`
	ExpiresAt          string  `json:"expiresAt"`
	PaidAt             string  `json:"paidAt,omitempty"`
	FulfilledAt        string  `json:"fulfilledAt,omitempty"`
	FulfillmentSummary string  `json:"fulfillmentSummary,omitempty"`
}

type paymentOrderResponse struct {
	paymentOrderPublicView
	PlanID    string `json:"planId,omitempty"`
	PlanName  string `json:"planName,omitempty"`
	Note      string `json:"note,omitempty"`
	QRContent string `json:"qrContent,omitempty"`
	QRImage   string `json:"qrImage,omitempty"`
}

type paymentCatalogResponse struct {
	Enabled          bool                       `json:"enabled"`
	ListenerOnline   bool                       `json:"listenerOnline"`
	AllowManualClaim bool                       `json:"allowManualClaim"`
	Channels         paymentChannelAvailability `json:"channels"`
	NoticeText       string                     `json:"noticeText,omitempty"`
	SKUs             []paymentSKUPublicView     `json:"skus"`
	Orders           []paymentOrderPublicView   `json:"orders"`
}

type paymentConfigResponse struct {
	paymentConfig
	RedroidTemplate string `json:"redroidTemplate"`
}

type paymentOrdersResponse struct {
	Orders        []paymentOrder        `json:"orders"`
	Listener      paymentListenerStatus `json:"listener"`
	WebhookEvents []paymentWebhookEvent `json:"webhookEvents"`
}

type paymentWebhookResponse struct {
	OK                 bool   `json:"ok"`
	Status             string `json:"status,omitempty"`
	OrderID            string `json:"orderId,omitempty"`
	OrderNo            string `json:"orderNo,omitempty"`
	FulfillmentSummary string `json:"fulfillmentSummary,omitempty"`
	Message            string `json:"message,omitempty"`
}

type paymentHTTPError struct {
	Status  int
	Message string
}

func (err paymentHTTPError) Error() string {
	return err.Message
}

func newPaymentHTTPError(status int, message string) error {
	return paymentHTTPError{Status: status, Message: message}
}

func writePaymentAPIError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	var paymentErr paymentHTTPError
	if errors.As(err, &paymentErr) && paymentErr.Status != 0 {
		status = paymentErr.Status
	}
	writeJSON(w, status, apiResponse{Message: err.Error()})
}

func writePaymentJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func generatePaymentWebhookSecret() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func defaultPaymentStore() (paymentStore, error) {
	secret, err := generatePaymentWebhookSecret()
	if err != nil {
		return paymentStore{}, err
	}
	return paymentStore{
		Config: paymentConfig{
			Enabled:             false,
			ListenerMode:        "redroid-webhook",
			WebhookSecret:       secret,
			OrderTTLSeconds:     300,
			MaxOffsetFen:        20,
			AllowManualClaim:    true,
			HeartbeatTimeoutSec: 120,
			Redroid: paymentRedroidTemplate{
				ContainerName: "unifiedproxy-redroid",
				AndroidImage:  "redroid/redroid:12.0.0-latest",
				ListenerApp:   "vmq",
				AutoStart:     false,
			},
			SKUs: []paymentSKU{
				{
					ID: "reset-current", Name: "刷新本期已用流量",
					Description: "清空本期已用流量并恢复订阅",
					Enabled:     true, PriceFen: 1000, Action: "reset_traffic",
				},
				{
					ID: "add-100g", Name: "叠加 100GB 流量包",
					Description: "在当前流量额度上叠加 100GB",
					Enabled:     true, PriceFen: 1500, Action: "add_traffic", AddTrafficGB: 100,
				},
			},
		},
		Listener:      paymentListenerStatus{},
		Orders:        []paymentOrder{},
		WebhookEvents: []paymentWebhookEvent{},
	}, nil
}

func normalizePaymentRedroidTemplate(template *paymentRedroidTemplate) {
	if template == nil {
		return
	}
	template.NASHost = strings.TrimSpace(template.NASHost)
	template.ContainerName = strings.TrimSpace(template.ContainerName)
	if template.ContainerName == "" {
		template.ContainerName = "unifiedproxy-redroid"
	}
	template.AndroidImage = strings.TrimSpace(template.AndroidImage)
	if template.AndroidImage == "" {
		template.AndroidImage = "redroid/redroid:12.0.0-latest"
	}
	template.ListenerApp = strings.ToLower(strings.TrimSpace(template.ListenerApp))
	if template.ListenerApp == "" {
		template.ListenerApp = "vmq"
	}
	template.PublicWebhookBase = strings.TrimRight(strings.TrimSpace(template.PublicWebhookBase), "/")
	template.AutoStart = false
}

func normalizePaymentStore(store *paymentStore) error {
	if strings.TrimSpace(store.Config.WebhookSecret) == "" {
		secret, err := generatePaymentWebhookSecret()
		if err != nil {
			return err
		}
		store.Config.WebhookSecret = secret
	}
	if store.Config.ListenerMode == "" {
		store.Config.ListenerMode = "redroid-webhook"
	}
	if store.Config.OrderTTLSeconds == 0 {
		store.Config.OrderTTLSeconds = 300
	}
	if store.Config.HeartbeatTimeoutSec <= 0 {
		store.Config.HeartbeatTimeoutSec = 120
	}
	normalizePaymentRedroidTemplate(&store.Config.Redroid)
	return nil
}

func loadPaymentStore(dir string) (paymentStore, error) {
	path := filepath.Join(dir, subscriptionPaymentFile)
	var store paymentStore
	err := fleet.ReadJSON(path, &store)
	if errors.Is(err, os.ErrNotExist) {
		store, err = defaultPaymentStore()
		if err != nil {
			return paymentStore{}, err
		}
		if err = fleet.WriteJSON(path, store); err != nil {
			return paymentStore{}, err
		}
		return store, nil
	}
	if err != nil {
		return paymentStore{}, err
	}
	before := store.Config.WebhookSecret
	if err = normalizePaymentStore(&store); err != nil {
		return paymentStore{}, err
	}
	if store.Config.WebhookSecret != before {
		if err = fleet.WriteJSON(path, store); err != nil {
			return paymentStore{}, err
		}
	}
	return store, nil
}

func (f *fleetConsole) loadPaymentStoreLocked() (paymentStore, error) {
	return loadPaymentStore(f.dataDir)
}

func (f *fleetConsole) savePaymentStoreLocked(store paymentStore) error {
	if len(store.Orders) > paymentMaxOrders {
		store.Orders = append([]paymentOrder(nil), store.Orders[len(store.Orders)-paymentMaxOrders:]...)
	}
	if len(store.WebhookEvents) > paymentMaxWebhookEvents {
		store.WebhookEvents = append([]paymentWebhookEvent(nil), store.WebhookEvents[len(store.WebhookEvents)-paymentMaxWebhookEvents:]...)
	}
	return fleet.WriteJSON(filepath.Join(f.dataDir, subscriptionPaymentFile), store)
}

func (f *fleetConsole) loadPaymentStoreForUpdateLocked(now time.Time) (paymentStore, error) {
	store, err := f.loadPaymentStoreLocked()
	if err != nil {
		return paymentStore{}, err
	}
	if expirePendingOrdersLocked(&store, now) {
		if err = f.savePaymentStoreLocked(store); err != nil {
			return paymentStore{}, err
		}
	}
	return store, nil
}

func paymentHasControlChars(value string, allowWhitespace bool) bool {
	for _, character := range value {
		if allowWhitespace && (character == '\n' || character == '\r' || character == '\t') {
			continue
		}
		if unicode.IsControl(character) {
			return true
		}
	}
	return false
}

func paymentSafeIdentifier(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for index, character := range value {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '-' || character == '_' || character == '.' {
			if index == 0 && (character == '-' || character == '_' || character == '.') {
				return false
			}
			continue
		}
		return false
	}
	return true
}

func validatePaymentPublicBase(value string) error {
	if value == "" {
		return nil
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return errors.New("PublicWebhookBase 必须是 http:// 或 https:// 地址")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" {
		return errors.New("PublicWebhookBase 必须是 http:// 或 https:// 地址")
	}
	if paymentHasControlChars(value, false) {
		return errors.New("PublicWebhookBase 包含无效控制字符")
	}
	return nil
}

func validatePaymentConfig(config *paymentConfig, existing paymentConfig) error {
	if config == nil {
		return errors.New("支付配置不能为空")
	}
	config.ListenerMode = strings.ToLower(strings.TrimSpace(config.ListenerMode))
	if config.ListenerMode == "" {
		config.ListenerMode = "redroid-webhook"
	}
	switch config.ListenerMode {
	case "redroid-webhook", "manual-only", "disabled":
	default:
		return errors.New("ListenerMode 仅支持 redroid-webhook、manual-only 或 disabled")
	}
	config.WebhookSecret = strings.TrimSpace(config.WebhookSecret)
	if config.WebhookSecret == "" {
		config.WebhookSecret = existing.WebhookSecret
	}
	if config.WebhookSecret == "" {
		secret, err := generatePaymentWebhookSecret()
		if err != nil {
			return err
		}
		config.WebhookSecret = secret
	}
	if len(config.WebhookSecret) > 256 || paymentHasControlChars(config.WebhookSecret, false) {
		return errors.New("WebhookSecret 无效")
	}
	if config.OrderTTLSeconds == 0 {
		config.OrderTTLSeconds = 300
	}
	if config.OrderTTLSeconds < 60 || config.OrderTTLSeconds > 1800 {
		return errors.New("OrderTTLSeconds 必须在 60 至 1800 之间")
	}
	if config.MaxOffsetFen < 0 || config.MaxOffsetFen > 99 {
		return errors.New("MaxOffsetFen 必须在 0 至 99 之间")
	}
	if config.HeartbeatTimeoutSec == 0 {
		config.HeartbeatTimeoutSec = 120
	}
	if config.HeartbeatTimeoutSec < 1 || config.HeartbeatTimeoutSec > 31536000 {
		return errors.New("HeartbeatTimeoutSec 无效")
	}
	config.AlipayQRContent = strings.TrimSpace(config.AlipayQRContent)
	config.AlipayQRImage = strings.TrimSpace(config.AlipayQRImage)
	config.WechatQRContent = strings.TrimSpace(config.WechatQRContent)
	config.WechatQRImage = strings.TrimSpace(config.WechatQRImage)
	config.NoticeText = strings.TrimSpace(config.NoticeText)
	if utf8.RuneCountInString(config.AlipayQRContent) > 4096 || utf8.RuneCountInString(config.WechatQRContent) > 4096 {
		return errors.New("收款码内容不得超过 4096 个字符")
	}
	if paymentHasControlChars(config.AlipayQRContent, false) || paymentHasControlChars(config.WechatQRContent, false) {
		return errors.New("收款码内容包含无效控制字符")
	}
	if err := validateSubscriptionPlanQRImage(config.AlipayQRImage); err != nil {
		return fmt.Errorf("支付宝收款码图片无效: %w", err)
	}
	if err := validateSubscriptionPlanQRImage(config.WechatQRImage); err != nil {
		return fmt.Errorf("微信收款码图片无效: %w", err)
	}
	if utf8.RuneCountInString(config.NoticeText) > 4000 || paymentHasControlChars(config.NoticeText, true) {
		return errors.New("支付提示语无效")
	}
	normalizePaymentRedroidTemplate(&config.Redroid)
	if len(config.Redroid.NASHost) > 255 || paymentHasControlChars(config.Redroid.NASHost, false) {
		return errors.New("NAS 主机地址无效")
	}
	if !paymentSafeIdentifier(config.Redroid.ContainerName) {
		return errors.New("Redroid 容器名称无效")
	}
	if len(config.Redroid.AndroidImage) > 255 || strings.ContainsAny(config.Redroid.AndroidImage, " \t\r\n") || paymentHasControlChars(config.Redroid.AndroidImage, false) {
		return errors.New("Redroid 镜像名称无效")
	}
	switch config.Redroid.ListenerApp {
	case "vmq", "macrodroid", "tasker", "custom":
	default:
		return errors.New("Redroid ListenerApp 仅支持 vmq、macrodroid、tasker 或 custom")
	}
	if err := validatePaymentPublicBase(config.Redroid.PublicWebhookBase); err != nil {
		return err
	}
	config.Redroid.AutoStart = false
	if len(config.SKUs) > 200 {
		return errors.New("支付 SKU 数量不得超过 200")
	}
	seenSKU := map[string]bool{}
	for index := range config.SKUs {
		sku := &config.SKUs[index]
		sku.ID = strings.TrimSpace(sku.ID)
		sku.Name = strings.TrimSpace(sku.Name)
		sku.Description = strings.TrimSpace(sku.Description)
		sku.Action = strings.TrimSpace(sku.Action)
		if !paymentSafeIdentifier(sku.ID) {
			return fmt.Errorf("第 %d 个 SKU 的 ID 无效", index+1)
		}
		if seenSKU[sku.ID] {
			return fmt.Errorf("SKU ID 重复: %s", sku.ID)
		}
		seenSKU[sku.ID] = true
		if sku.Name == "" || utf8.RuneCountInString(sku.Name) > 80 || paymentHasControlChars(sku.Name, false) {
			return fmt.Errorf("SKU %s 的名称无效", sku.ID)
		}
		if utf8.RuneCountInString(sku.Description) > 500 || paymentHasControlChars(sku.Description, true) {
			return fmt.Errorf("SKU %s 的描述无效", sku.ID)
		}
		if sku.PriceFen < 1 || sku.PriceFen > 10000000 {
			return fmt.Errorf("SKU %s 的价格必须在 1 至 10000000 分之间", sku.ID)
		}
		switch sku.Action {
		case "reset_traffic":
		case "add_traffic":
			if math.IsNaN(sku.AddTrafficGB) || math.IsInf(sku.AddTrafficGB, 0) || sku.AddTrafficGB <= 0 || sku.AddTrafficGB > 1e9 {
				return fmt.Errorf("SKU %s 的 AddTrafficGB 无效", sku.ID)
			}
		case "extend_expiry", "extend_and_reset":
			if sku.ExtendDays < 1 || sku.ExtendDays > 365000 {
				return fmt.Errorf("SKU %s 的 ExtendDays 无效", sku.ID)
			}
		default:
			return fmt.Errorf("SKU %s 的 Action 无效", sku.ID)
		}
		if math.IsNaN(sku.AddTrafficGB) || math.IsInf(sku.AddTrafficGB, 0) || sku.AddTrafficGB < 0 || sku.AddTrafficGB > 1e9 {
			return fmt.Errorf("SKU %s 的 AddTrafficGB 无效", sku.ID)
		}
		if sku.ExtendDays < 0 || sku.ExtendDays > 365000 {
			return fmt.Errorf("SKU %s 的 ExtendDays 无效", sku.ID)
		}
		if len(sku.PlanIDs) > 200 {
			return fmt.Errorf("SKU %s 的 PlanIDs 过多", sku.ID)
		}
		planIDs := make([]string, 0, len(sku.PlanIDs))
		seenPlan := map[string]bool{}
		for _, planID := range sku.PlanIDs {
			planID = strings.TrimSpace(planID)
			if planID == "" || seenPlan[planID] {
				continue
			}
			seenPlan[planID] = true
			planIDs = append(planIDs, planID)
		}
		sku.PlanIDs = planIDs
	}
	return nil
}

func parsePaymentDecimalFen(raw string) (int64, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, errors.New("金额不能为空")
	}
	if value[0] == '-' || value[0] == '+' {
		return 0, errors.New("金额无效")
	}
	whole := value
	fraction := ""
	if dot := strings.IndexByte(value, '.'); dot >= 0 {
		if strings.IndexByte(value[dot+1:], '.') >= 0 {
			return 0, errors.New("金额格式无效")
		}
		whole = value[:dot]
		fraction = value[dot+1:]
		if whole == "" || fraction == "" || len(fraction) > 2 {
			return 0, errors.New("金额最多保留两位小数")
		}
	}
	if whole == "" || len(whole) > 16 {
		return 0, errors.New("金额格式无效")
	}
	for _, character := range whole {
		if character < '0' || character > '9' {
			return 0, errors.New("金额格式无效")
		}
	}
	for _, character := range fraction {
		if character < '0' || character > '9' {
			return 0, errors.New("金额格式无效")
		}
	}
	wholeFen, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || wholeFen > math.MaxInt64/100 {
		return 0, errors.New("金额过大")
	}
	fen := wholeFen * 100
	if len(fraction) == 1 {
		fraction += "0"
	}
	if fraction != "" {
		fractionFen, _ := strconv.ParseInt(fraction, 10, 64)
		fen += fractionFen
	}
	return fen, nil
}

func paymentListContains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func paymentChannelConfigured(config paymentConfig, channel string) (string, string, bool) {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "alipay":
		content, image := strings.TrimSpace(config.AlipayQRContent), strings.TrimSpace(config.AlipayQRImage)
		return content, image, config.AlipayEnabled && (content != "" || image != "")
	case "wechat":
		content, image := strings.TrimSpace(config.WechatQRContent), strings.TrimSpace(config.WechatQRImage)
		return content, image, config.WechatEnabled && (content != "" || image != "")
	default:
		return "", "", false
	}
}

func normalizePaymentChannel(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "alipay", "2":
		return "alipay"
	case "wechat", "wechatpay", "wxpay", "1":
		return "wechat"
	default:
		return ""
	}
}

func paymentChannelTypeCode(channel string) string {
	if channel == "wechat" {
		return "1"
	}
	return "2"
}

func paymentListenerOnlineAt(store paymentStore, now time.Time) bool {
	timeout := store.Config.HeartbeatTimeoutSec
	if timeout <= 0 {
		timeout = 120
	}
	if store.Listener.LastHeartbeatAt == "" {
		return false
	}
	last, err := time.Parse(time.RFC3339, store.Listener.LastHeartbeatAt)
	if err != nil {
		return false
	}
	return now.Sub(last) <= time.Duration(timeout)*time.Second
}

func paymentListenerStatusAt(store paymentStore, now time.Time) paymentListenerStatus {
	status := store.Listener
	status.Online = paymentListenerOnlineAt(store, now)
	return status
}

func appendPaymentOrder(store *paymentStore, order paymentOrder) {
	store.Orders = append(store.Orders, order)
	if len(store.Orders) > paymentMaxOrders {
		store.Orders = append([]paymentOrder(nil), store.Orders[len(store.Orders)-paymentMaxOrders:]...)
	}
}

func appendPaymentWebhookEvent(store *paymentStore, event paymentWebhookEvent) {
	store.WebhookEvents = append(store.WebhookEvents, event)
	if len(store.WebhookEvents) > paymentMaxWebhookEvents {
		store.WebhookEvents = append([]paymentWebhookEvent(nil), store.WebhookEvents[len(store.WebhookEvents)-paymentMaxWebhookEvents:]...)
	}
}

func paymentSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func paymentHMACSHA256(secret string, data []byte) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

func paymentWebhookSecretKeys(secret string) [][]byte {
	keys := [][]byte{[]byte(secret)}
	if decoded, err := hex.DecodeString(strings.TrimSpace(secret)); err == nil && len(decoded) > 0 {
		keys = append(keys, decoded)
	}
	return keys
}

func paymentOrderPublic(order paymentOrder) paymentOrderPublicView {
	return paymentOrderPublicView{
		ID: order.ID, OrderNo: order.OrderNo, SKUID: order.SKUID, SKUName: order.SKUName,
		Action: order.Action, AddTrafficGB: order.AddTrafficGB, ExtendDays: order.ExtendDays,
		Channel: order.Channel, OriginalFen: order.OriginalFen, PayableFen: order.PayableFen,
		ConfirmCode: order.ConfirmCode, Status: order.Status, CreatedAt: order.CreatedAt,
		ExpiresAt: order.ExpiresAt, PaidAt: order.PaidAt, FulfilledAt: order.FulfilledAt,
		FulfillmentSummary: order.FulfillmentSummary,
	}
}

func paymentOrderResponseFor(order paymentOrder, store paymentStore, includeQR bool) paymentOrderResponse {
	response := paymentOrderResponse{
		paymentOrderPublicView: paymentOrderPublic(order),
		PlanID:                 order.PlanID,
		PlanName:               order.PlanName,
		Note:                   order.Note,
	}
	if includeQR && store.Config.Enabled {
		if content, image, ok := paymentChannelConfigured(store.Config, order.Channel); ok {
			response.QRContent = content
			response.QRImage = image
		}
	}
	return response
}

func expirePendingOrdersLocked(store *paymentStore, now time.Time) bool {
	changed := false
	for index := range store.Orders {
		order := &store.Orders[index]
		if order.Status != "pending" {
			continue
		}
		expires, err := time.Parse(time.RFC3339, order.ExpiresAt)
		if err != nil || !now.Before(expires) {
			order.Status = "expired"
			changed = true
		}
	}
	return changed
}

func paymentSKUApplicable(sku paymentSKU, planID string) bool {
	return len(sku.PlanIDs) == 0 || paymentListContains(sku.PlanIDs, planID)
}

func allocatePaymentAmount(original int64, maxOffset int64, used map[int64]bool) (int64, bool) {
	if original <= 0 || maxOffset < 0 {
		return 0, false
	}
	for offset := int64(0); offset <= maxOffset; offset++ {
		if offset == 0 {
			if !used[original] {
				return original, true
			}
			continue
		}
		for _, candidate := range []int64{original - offset, original + offset} {
			if candidate > 0 && !used[candidate] {
				return candidate, true
			}
		}
	}
	return 0, false
}

func newPaymentOrderNo(store *paymentStore, now time.Time) (string, error) {
	existing := map[string]bool{}
	for _, order := range store.Orders {
		existing[order.OrderNo] = true
	}
	for attempt := 0; attempt < 64; attempt++ {
		suffix := make([]byte, 4)
		if _, err := rand.Read(suffix); err != nil {
			return "", err
		}
		candidate := "UP" + now.Format("20060102150405") + strings.ToUpper(hex.EncodeToString(suffix))
		if !existing[candidate] {
			return candidate, nil
		}
	}
	return "", errors.New("无法生成唯一订单号")
}

func newPaymentConfirmCode() (string, error) {
	value, err := rand.Int(rand.Reader, big.NewInt(10000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%04d", value.Int64()), nil
}

func (f *fleetConsole) createPaymentOrder(store *paymentStore, plan subscriptionPlan, skuID, channel string, now time.Time) (paymentOrder, error) {
	if store == nil {
		return paymentOrder{}, newPaymentHTTPError(http.StatusBadRequest, "payment store unavailable")
	}
	if !store.Config.Enabled {
		return paymentOrder{}, newPaymentHTTPError(http.StatusForbidden, "payment disabled")
	}
	channel = normalizePaymentChannel(channel)
	if channel == "" {
		return paymentOrder{}, newPaymentHTTPError(http.StatusBadRequest, "payment channel unavailable")
	}
	if _, _, ok := paymentChannelConfigured(store.Config, channel); !ok {
		return paymentOrder{}, newPaymentHTTPError(http.StatusBadRequest, "payment channel unavailable")
	}
	skuID = strings.TrimSpace(skuID)
	skuIndex := -1
	for index := range store.Config.SKUs {
		sku := store.Config.SKUs[index]
		if sku.ID == skuID && sku.Enabled && paymentSKUApplicable(sku, plan.ID) {
			skuIndex = index
			break
		}
	}
	if skuIndex < 0 {
		return paymentOrder{}, newPaymentHTTPError(http.StatusBadRequest, "payment sku unavailable")
	}
	sku := store.Config.SKUs[skuIndex]

	expirePendingOrdersLocked(store, now)
	matchingIndex := -1
	otherPending := false
	for index := range store.Orders {
		order := store.Orders[index]
		if order.PlanID != plan.ID || order.Status != "pending" {
			continue
		}
		if order.SKUID == sku.ID && order.Channel == channel {
			matchingIndex = index
			break
		}
		otherPending = true
	}
	if matchingIndex >= 0 {
		return store.Orders[matchingIndex], nil
	}
	if otherPending {
		return paymentOrder{}, newPaymentHTTPError(http.StatusConflict, "another payment order is already pending for this plan")
	}
	used := map[int64]bool{}
	for _, order := range store.Orders {
		if order.Status == "pending" && order.Channel == channel {
			used[order.PayableFen] = true
		}
	}
	payableFen, ok := allocatePaymentAmount(sku.PriceFen, store.Config.MaxOffsetFen, used)
	if !ok {
		return paymentOrder{}, newPaymentHTTPError(http.StatusConflict, "当前支付通道繁忙，请稍后再试")
	}
	orderNo, err := newPaymentOrderNo(store, now)
	if err != nil {
		return paymentOrder{}, err
	}
	confirmCode, err := newPaymentConfirmCode()
	if err != nil {
		return paymentOrder{}, err
	}
	ttl := store.Config.OrderTTLSeconds
	if ttl <= 0 {
		ttl = 300
	}
	order := paymentOrder{
		ID:           fleet.ID(),
		OrderNo:      orderNo,
		PlanID:       plan.ID,
		PlanName:     plan.Name,
		SKUID:        sku.ID,
		SKUName:      sku.Name,
		Action:       sku.Action,
		AddTrafficGB: sku.AddTrafficGB,
		ExtendDays:   sku.ExtendDays,
		Channel:      channel,
		OriginalFen:  sku.PriceFen,
		PayableFen:   payableFen,
		ConfirmCode:  confirmCode,
		Status:       "pending",
		CreatedAt:    now.Format(time.RFC3339),
		ExpiresAt:    now.Add(time.Duration(ttl) * time.Second).Format(time.RFC3339),
	}
	appendPaymentOrder(store, order)
	return order, nil
}

func paymentTrafficBytes(gb float64) (uint64, error) {
	if math.IsNaN(gb) || math.IsInf(gb, 0) || gb <= 0 {
		return 0, errors.New("叠加流量无效")
	}
	rounded := math.Round(gb * 1073741824)
	if rounded < 1 || rounded >= math.Pow(2, 64) {
		return 0, errors.New("叠加流量超出范围")
	}
	return uint64(rounded), nil
}

func (f *fleetConsole) fulfillPaymentOrderLocked(store *paymentStore, orderIndex int, now time.Time, event *paymentWebhookEvent) (string, error) {
	if store == nil || orderIndex < 0 || orderIndex >= len(store.Orders) {
		return "", errors.New("payment order not found")
	}
	order := store.Orders[orderIndex]
	if order.Status == "fulfilled" {
		return order.FulfillmentSummary, nil
	}
	if order.Status == "cancelled" {
		return "", newPaymentHTTPError(http.StatusConflict, "cancelled payment order cannot be fulfilled")
	}
	planStore, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		return "", err
	}
	originalPlanStore := cloneSubscriptionPlanStore(planStore)
	nodes := newPlanNodeLookup(f.store)
	accountPlans(&planStore, nodes, now)
	planIndex := -1
	for index := range planStore.Plans {
		if planStore.Plans[index].ID == order.PlanID {
			planIndex = index
			break
		}
	}
	if planIndex < 0 {
		return "", newPaymentHTTPError(http.StatusNotFound, "subscription plan not found")
	}
	originalOrder := store.Orders[orderIndex]
	originalEvents := append([]paymentWebhookEvent(nil), store.WebhookEvents...)
	plan := planStore.Plans[planIndex]
	wasSuspended := plan.suspended(now)
	summary := ""
	switch order.Action {
	case "reset_traffic":
		plan.reset(now)
		summary = "已重置本期已用流量"
	case "add_traffic":
		addBytes, err := paymentTrafficBytes(order.AddTrafficGB)
		if err != nil {
			return "", err
		}
		if plan.TrafficLimit == 0 {
			summary = "方案为不限量，叠加流量包保持不限量"
		} else {
			if addBytes > ^uint64(0)-plan.TrafficLimit {
				return "", errors.New("方案流量额度溢出")
			}
			plan.TrafficLimit += addBytes
			summary = fmt.Sprintf("已增加 %.2f GB 流量额度", order.AddTrafficGB)
		}
	case "extend_expiry", "extend_and_reset":
		if order.ExtendDays <= 0 {
			return "", errors.New("延长天数无效")
		}
		baseMillis := now.UnixMilli()
		if plan.ExpiryTime > baseMillis {
			baseMillis = plan.ExpiryTime
		}
		const dayMillis = int64(24 * time.Hour / time.Millisecond)
		if int64(order.ExtendDays) > (math.MaxInt64-baseMillis)/dayMillis {
			return "", errors.New("到期时间超出范围")
		}
		plan.ExpiryTime = baseMillis + int64(order.ExtendDays)*dayMillis
		summary = fmt.Sprintf("到期时间延长 %d 天", order.ExtendDays)
		if order.Action == "extend_and_reset" {
			plan.reset(now)
			summary += "并已重置本期已用流量"
		}
	default:
		return "", errors.New("不支持的履约动作")
	}
	if wasSuspended && !plan.suspended(now) {
		summary += "；订阅已恢复"
	} else if !plan.Enabled {
		summary += "；方案仍由管理员关闭"
	}
	planStore.Plans[planIndex] = plan
	planStore.rememberPolicyNodes()
	nowText := now.Format(time.RFC3339)
	if event != nil && strings.TrimSpace(event.Fingerprint) != "" && order.ExternalFingerprint == "" {
		order.ExternalFingerprint = strings.TrimSpace(event.Fingerprint)
	}
	order.Status = "fulfilled"
	if order.PaidAt == "" {
		order.PaidAt = nowText
	}
	order.FulfilledAt = nowText
	order.FulfillmentSummary = summary
	store.Orders[orderIndex] = order
	if event != nil {
		matchedEvent := *event
		if matchedEvent.ID == "" {
			matchedEvent.ID = fleet.ID()
		}
		if matchedEvent.ReceivedAt == "" {
			matchedEvent.ReceivedAt = nowText
		}
		matchedEvent.MatchedID = order.ID
		matchedEvent.Status = "matched"
		matchedEvent.Detail = summary
		appendPaymentWebhookEvent(store, matchedEvent)
	}
	if err = f.saveSubscriptionPlans(planStore); err != nil {
		store.Orders[orderIndex] = originalOrder
		store.WebhookEvents = originalEvents
		return "", err
	}
	if err = f.savePaymentStoreLocked(*store); err != nil {
		store.Orders[orderIndex] = originalOrder
		store.WebhookEvents = originalEvents
		_ = f.saveSubscriptionPlans(originalPlanStore)
		return "", err
	}
	if err = f.syncSubscriptionPolicies(planStore, nodes, now); err != nil {
		log.Printf("payment fulfillment policy sync: %v", err)
	}
	return summary, nil
}

func findPaymentOrderIndex(store *paymentStore, id string) int {
	if store == nil {
		return -1
	}
	for index := range store.Orders {
		if store.Orders[index].ID == id {
			return index
		}
	}
	return -1
}

type paymentWebhookMeta struct {
	Format       string
	Channel      string
	AmountFen    int64
	Fingerprint  string
	RawText      string
	TimestampRaw string
	Signature    string
	RawType      string
	RawPrice     string
	RawT         string
	RawBodyHash  string
}

func readPaymentRequestBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return []byte{}, nil
	}
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, paymentWebhookBodyLimit+1))
	if err != nil {
		return nil, err
	}
	if len(body) > paymentWebhookBodyLimit {
		return nil, errors.New("webhook payload too large")
	}
	return body, nil
}

func decodePaymentRequestFields(rawBody []byte) (map[string]json.RawMessage, url.Values, error) {
	trimmed := bytes.TrimSpace(rawBody)
	if len(trimmed) == 0 {
		return nil, url.Values{}, nil
	}
	if trimmed[0] == '{' {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &fields); err != nil {
			return nil, nil, errors.New("invalid JSON payload")
		}
		return fields, nil, nil
	}
	form, err := url.ParseQuery(string(rawBody))
	if err != nil {
		return nil, nil, errors.New("invalid form payload")
	}
	return nil, form, nil
}

func paymentJSONFieldString(raw json.RawMessage) (string, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false, nil
	}
	if trimmed[0] == '"' {
		var value string
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return "", true, errors.New("invalid JSON string field")
		}
		return value, true, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", true, errors.New("invalid JSON field")
	}
	switch typed := value.(type) {
	case json.Number:
		return typed.String(), true, nil
	case string:
		return typed, true, nil
	default:
		return "", true, errors.New("field must be a string or number")
	}
}

func paymentParam(jsonFields map[string]json.RawMessage, form, query url.Values, key string) (string, bool, error) {
	if jsonFields != nil {
		if raw, ok := jsonFields[key]; ok {
			return paymentJSONFieldString(raw)
		}
	}
	if form != nil {
		if values, ok := form[key]; ok && len(values) > 0 {
			return values[0], true, nil
		}
	}
	if query != nil {
		if values, ok := query[key]; ok && len(values) > 0 {
			return values[0], true, nil
		}
	}
	return "", false, nil
}

func paymentAmountFenFromJSONFields(fields map[string]json.RawMessage) (int64, error) {
	if raw, ok := fields["amountFen"]; ok {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			value, present, err := paymentJSONFieldString(raw)
			if err != nil || !present {
				return 0, errors.New("invalid amountFen")
			}
			fen, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil || fen <= 0 {
				return 0, errors.New("invalid amountFen")
			}
			return fen, nil
		}
	}
	if raw, ok := fields["amount"]; ok {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			value, present, err := paymentJSONFieldString(raw)
			if err != nil || !present {
				return 0, errors.New("invalid amount")
			}
			fen, err := parsePaymentDecimalFen(value)
			if err != nil || fen <= 0 {
				return 0, errors.New("invalid amount")
			}
			return fen, nil
		}
	}
	return 0, errors.New("missing payment amount")
}

func normalizePaymentFingerprint(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) > 256 || paymentHasControlChars(value, false) {
		return "", errors.New("invalid payment fingerprint")
	}
	return value, nil
}

func derivePaymentFingerprint(meta paymentWebhookMeta, rawBody []byte) string {
	hash := sha256.New()
	fmt.Fprintf(hash, "%s\x00%s\x00%d\x00%s\x00%s\x00", meta.Format, meta.Channel, meta.AmountFen, meta.TimestampRaw, meta.RawText)
	_, _ = hash.Write(rawBody)
	return hex.EncodeToString(hash.Sum(nil))
}

func parsePaymentWebhookMeta(rawBody []byte, headers http.Header, query url.Values) (paymentWebhookMeta, error) {
	meta := paymentWebhookMeta{RawBodyHash: paymentSHA256Hex(rawBody)}
	timestampHeader := strings.TrimSpace(headers.Get("X-UP-Timestamp"))
	signatureHeader := strings.TrimSpace(headers.Get("X-UP-Signature"))
	if timestampHeader != "" || signatureHeader != "" {
		meta.Format = "standard"
		meta.TimestampRaw = timestampHeader
		meta.Signature = signatureHeader
		jsonFields, _, err := decodePaymentRequestFields(rawBody)
		if err != nil {
			return meta, err
		}
		if jsonFields == nil {
			return meta, errors.New("standard webhook body must be JSON")
		}
		channelRaw, ok, err := paymentParam(jsonFields, nil, query, "channel")
		if err != nil {
			return meta, err
		}
		if !ok || strings.TrimSpace(channelRaw) == "" {
			channelRaw, _, err = paymentParam(jsonFields, nil, query, "type")
			if err != nil {
				return meta, err
			}
		}
		meta.Channel = normalizePaymentChannel(channelRaw)
		if meta.Channel == "" {
			return meta, errors.New("invalid payment channel")
		}
		amountFen, err := paymentAmountFenFromJSONFields(jsonFields)
		if err != nil {
			return meta, err
		}
		meta.AmountFen = amountFen
		fingerprintRaw, _, err := paymentParam(jsonFields, nil, query, "fingerprint")
		if err != nil {
			return meta, err
		}
		meta.Fingerprint, err = normalizePaymentFingerprint(fingerprintRaw)
		if err != nil {
			return meta, err
		}
		meta.RawText, _, err = paymentParam(jsonFields, nil, query, "rawText")
		if err != nil {
			return meta, err
		}
		if utf8.RuneCountInString(meta.RawText) > 1024 {
			meta.RawText = string([]rune(meta.RawText)[:1024])
		}
		if meta.Fingerprint == "" {
			meta.Fingerprint = derivePaymentFingerprint(meta, rawBody)
		}
		return meta, nil
	}

	jsonFields, form, err := decodePaymentRequestFields(rawBody)
	if err != nil {
		return meta, err
	}
	rawType, hasType, typeErr := paymentParam(jsonFields, form, query, "type")
	rawPrice, hasPrice, priceErr := paymentParam(jsonFields, form, query, "price")
	rawT, hasT, tErr := paymentParam(jsonFields, form, query, "t")
	sign, hasSign, signErr := paymentParam(jsonFields, form, query, "sign")
	if typeErr != nil || priceErr != nil || tErr != nil || signErr != nil {
		return meta, errors.New("invalid VMQ webhook fields")
	}
	meta.Format = "vmq"
	meta.RawType, meta.RawPrice, meta.RawT = rawType, rawPrice, rawT
	meta.TimestampRaw = rawT
	meta.Signature = sign
	meta.Channel = normalizePaymentChannel(rawType)
	if amount, amountErr := parsePaymentDecimalFen(rawPrice); amountErr == nil && amount > 0 {
		meta.AmountFen = amount
	}
	fingerprintRaw, _, _ := paymentParam(jsonFields, form, query, "fingerprint")
	if fingerprint, fingerprintErr := normalizePaymentFingerprint(fingerprintRaw); fingerprintErr == nil {
		meta.Fingerprint = fingerprint
	}
	meta.RawText, _, _ = paymentParam(jsonFields, form, query, "rawText")
	if utf8.RuneCountInString(meta.RawText) > 1024 {
		meta.RawText = string([]rune(meta.RawText)[:1024])
	}
	if !hasType || !hasPrice || !hasT || !hasSign {
		if meta.Channel == "" && meta.AmountFen == 0 && !hasSign {
			channelRaw, _, _ := paymentParam(jsonFields, form, query, "channel")
			meta.Channel = normalizePaymentChannel(channelRaw)
			if jsonFields != nil {
				if amount, amountErr := paymentAmountFenFromJSONFields(jsonFields); amountErr == nil {
					meta.AmountFen = amount
				}
			}
		}
		return meta, errors.New("missing webhook signature fields")
	}
	if rawType == "" || rawPrice == "" || rawT == "" || sign == "" {
		return meta, errors.New("incomplete VMQ webhook payload")
	}
	if meta.Channel == "" {
		return meta, errors.New("invalid payment channel")
	}
	if meta.AmountFen <= 0 {
		return meta, errors.New("invalid payment amount")
	}
	if meta.Fingerprint == "" {
		meta.Fingerprint = derivePaymentFingerprint(meta, rawBody)
	}
	return meta, nil
}

func parsePaymentWebhookTimestamp(raw string) (int64, error) {
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || value <= 0 {
		return 0, errors.New("invalid webhook timestamp")
	}
	if value > 100000000000 {
		value /= 1000
	}
	return value, nil
}

func paymentTimestampFresh(timestamp int64, now time.Time) bool {
	nowUnix := now.Unix()
	return timestamp >= nowUnix-paymentWebhookReplayWindowSec && timestamp <= nowUnix+paymentWebhookReplayWindowSec
}

func normalizePaymentHexSignature(value string) string {
	value = strings.TrimSpace(value)
	lower := strings.ToLower(value)
	for _, prefix := range []string{"hmac-sha256=", "hmac-sha256:", "sha256=", "sha256:"} {
		if strings.HasPrefix(lower, prefix) {
			return strings.TrimSpace(value[len(prefix):])
		}
	}
	return value
}

func decodePaymentSignature(value string) ([]byte, error) {
	decoded, err := hex.DecodeString(normalizePaymentHexSignature(value))
	if err != nil || len(decoded) != sha256.Size {
		return nil, errors.New("invalid webhook signature")
	}
	return decoded, nil
}

func uniquePaymentStrings(values ...string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		seen := false
		for _, existing := range result {
			if existing == value {
				seen = true
				break
			}
		}
		if !seen {
			result = append(result, value)
		}
	}
	return result
}

func verifyPaymentWebhookSignature(secret string, meta paymentWebhookMeta, rawBody []byte, now time.Time) error {
	if strings.TrimSpace(secret) == "" {
		return errors.New("invalid webhook signature")
	}
	timestamp, err := parsePaymentWebhookTimestamp(meta.TimestampRaw)
	if err != nil {
		return err
	}
	if !paymentTimestampFresh(timestamp, now) {
		return errors.New("webhook timestamp outside replay window")
	}
	provided, err := decodePaymentSignature(meta.Signature)
	if err != nil {
		return err
	}
	candidates := make([][]byte, 0, 64)
	keys := paymentWebhookSecretKeys(secret)
	switch meta.Format {
	case "standard":
		for _, key := range keys {
			candidates = append(candidates, paymentHMACSHA256(string(key), []byte(meta.TimestampRaw+"."+string(rawBody))))
		}
	case "vmq":
		types := uniquePaymentStrings(meta.RawType, strings.TrimSpace(meta.RawType), paymentChannelTypeCode(meta.Channel), meta.Channel)
		prices := uniquePaymentStrings(meta.RawPrice, strings.TrimSpace(meta.RawPrice))
		times := uniquePaymentStrings(meta.RawT, strings.TrimSpace(meta.RawT))
		for _, key := range keys {
			keyText := string(key)
			for _, typeValue := range types {
				for _, priceValue := range prices {
					for _, timeValue := range times {
						combined := typeValue + priceValue + timeValue
						plain := sha256.Sum256([]byte(combined + keyText))
						candidates = append(candidates, append([]byte(nil), plain[:]...))
						candidates = append(candidates, paymentHMACSHA256(keyText, []byte(combined)))
						candidates = append(candidates, paymentHMACSHA256(keyText, []byte(typeValue+"."+priceValue+"."+timeValue)))
					}
				}
			}
			candidates = append(candidates,
				paymentHMACSHA256(keyText, []byte(strings.TrimSpace(meta.TimestampRaw)+"."+string(rawBody))),
			)
		}
	default:
		return errors.New("invalid webhook signature")
	}
	valid := false
	for _, candidate := range candidates {
		if hmac.Equal(provided, candidate) {
			valid = true
		}
	}
	if !valid {
		return errors.New("invalid webhook signature")
	}
	return nil
}

type paymentHeartbeatMeta struct {
	Format       string
	DeviceName   string
	AppVersion   string
	TimestampRaw string
	Signature    string
	RawBodyHash  string
}

func parsePaymentHeartbeatMeta(rawBody []byte, headers http.Header, query url.Values) (paymentHeartbeatMeta, error) {
	meta := paymentHeartbeatMeta{RawBodyHash: paymentSHA256Hex(rawBody)}
	jsonFields, form, err := decodePaymentRequestFields(rawBody)
	if err != nil {
		return meta, err
	}
	meta.DeviceName, _, _ = paymentParam(jsonFields, form, query, "deviceName")
	meta.AppVersion, _, _ = paymentParam(jsonFields, form, query, "appVersion")
	meta.DeviceName = truncateSubscriptionPlanAuditText(meta.DeviceName, 120)
	meta.AppVersion = truncateSubscriptionPlanAuditText(meta.AppVersion, 64)
	timestampHeader := strings.TrimSpace(headers.Get("X-UP-Timestamp"))
	signatureHeader := strings.TrimSpace(headers.Get("X-UP-Signature"))
	if timestampHeader != "" && signatureHeader != "" {
		meta.Format = "standard"
		meta.TimestampRaw = timestampHeader
		meta.Signature = signatureHeader
		return meta, nil
	}
	sign, hasSign, signErr := paymentParam(jsonFields, form, query, "sign")
	if signErr != nil {
		return meta, errors.New("invalid heartbeat signature fields")
	}
	if hasSign {
		timestamp, hasTimestamp, timestampErr := paymentParam(jsonFields, form, query, "t")
		if !hasTimestamp {
			timestamp, hasTimestamp, timestampErr = paymentParam(jsonFields, form, query, "timestamp")
		}
		if timestampErr != nil {
			return meta, errors.New("invalid heartbeat signature fields")
		}
		if !hasTimestamp && timestampHeader != "" {
			timestamp, hasTimestamp = timestampHeader, true
		}
		meta.Format = "vmq"
		meta.Signature = sign
		meta.TimestampRaw = timestamp
		return meta, nil
	}
	if timestampHeader != "" || signatureHeader != "" {
		meta.Format = "standard"
		meta.TimestampRaw = timestampHeader
		meta.Signature = signatureHeader
	}
	return meta, nil
}

func verifyPaymentHeartbeatSignature(secret string, meta paymentHeartbeatMeta, rawBody []byte, now time.Time) error {
	if strings.TrimSpace(secret) == "" {
		return errors.New("invalid webhook signature")
	}
	timestamp, err := parsePaymentWebhookTimestamp(meta.TimestampRaw)
	if err != nil {
		return err
	}
	if !paymentTimestampFresh(timestamp, now) {
		return errors.New("webhook timestamp outside replay window")
	}
	provided, err := decodePaymentSignature(meta.Signature)
	if err != nil {
		return err
	}
	candidates := make([][]byte, 0, 8)
	timestampRaw := strings.TrimSpace(meta.TimestampRaw)
	keys := paymentWebhookSecretKeys(secret)
	if meta.Format == "standard" {
		for _, key := range keys {
			candidates = append(candidates, paymentHMACSHA256(string(key), []byte(timestampRaw+"."+string(rawBody))))
		}
	} else if meta.Format == "vmq" {
		for _, key := range keys {
			keyText := string(key)
			plain := sha256.Sum256([]byte(timestampRaw + keyText))
			candidates = append(candidates,
				append([]byte(nil), plain[:]...),
				paymentHMACSHA256(keyText, []byte(timestampRaw+"."+string(rawBody))),
				paymentHMACSHA256(keyText, []byte(timestampRaw+string(rawBody))),
				paymentHMACSHA256(keyText, []byte(timestampRaw)),
			)
		}
	} else {
		return errors.New("invalid webhook signature")
	}
	valid := false
	for _, candidate := range candidates {
		if hmac.Equal(provided, candidate) {
			valid = true
		}
	}
	if !valid {
		return errors.New("invalid webhook signature")
	}
	return nil
}

func paymentRejectedEvent(meta paymentWebhookMeta, now time.Time, detail string) paymentWebhookEvent {
	fingerprint := meta.Fingerprint
	if fingerprint == "" {
		fingerprint = meta.RawBodyHash
	}
	return paymentWebhookEvent{
		ID: fleet.ID(), ReceivedAt: now.Format(time.RFC3339), Channel: meta.Channel,
		AmountFen: meta.AmountFen, Fingerprint: fingerprint, Status: "rejected", Detail: detail,
	}
}

func findDuplicatePaymentFingerprint(store paymentStore, fingerprint string) (bool, string) {
	if fingerprint == "" {
		return false, ""
	}
	for index := len(store.Orders) - 1; index >= 0; index-- {
		order := store.Orders[index]
		if order.ExternalFingerprint != "" && order.ExternalFingerprint == fingerprint {
			return true, order.ID
		}
	}
	for index := len(store.WebhookEvents) - 1; index >= 0; index-- {
		event := store.WebhookEvents[index]
		if event.Fingerprint == fingerprint && event.Status == "matched" {
			return true, event.MatchedID
		}
	}
	return false, ""
}

func (a *App) processPaymentPersonalWebhook(w http.ResponseWriter, r *http.Request, requireEnabled bool) {
	rawBody, err := readPaymentRequestBody(r)
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, apiResponse{Message: err.Error()})
		return
	}
	meta, parseErr := parsePaymentWebhookMeta(rawBody, r.Header, r.URL.Query())
	now := a.subscriptionPlanTime()
	f := a.fleet
	f.mu.Lock()
	defer f.mu.Unlock()
	store, err := f.loadPaymentStoreForUpdateLocked(now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: "payment store unavailable"})
		return
	}
	if requireEnabled && (!store.Config.Enabled || store.Config.ListenerMode != "redroid-webhook") {
		appendPaymentWebhookEvent(&store, paymentRejectedEvent(meta, now, "payment disabled"))
		if saveErr := f.savePaymentStoreLocked(store); saveErr != nil {
			log.Printf("payment webhook event save: %v", saveErr)
		}
		writeJSON(w, http.StatusForbidden, apiResponse{Message: "payment disabled"})
		return
	}
	if parseErr != nil {
		appendPaymentWebhookEvent(&store, paymentRejectedEvent(meta, now, parseErr.Error()))
		if saveErr := f.savePaymentStoreLocked(store); saveErr != nil {
			log.Printf("payment webhook event save: %v", saveErr)
		}
		writeJSON(w, http.StatusBadRequest, apiResponse{Message: parseErr.Error()})
		return
	}
	if err = verifyPaymentWebhookSignature(store.Config.WebhookSecret, meta, rawBody, now); err != nil {
		appendPaymentWebhookEvent(&store, paymentRejectedEvent(meta, now, err.Error()))
		if saveErr := f.savePaymentStoreLocked(store); saveErr != nil {
			log.Printf("payment webhook event save: %v", saveErr)
		}
		writeJSON(w, http.StatusUnauthorized, apiResponse{Message: err.Error()})
		return
	}
	if meta.Fingerprint == "" {
		meta.Fingerprint = meta.RawBodyHash
	}
	if duplicate, matchedID := findDuplicatePaymentFingerprint(store, meta.Fingerprint); duplicate {
		appendPaymentWebhookEvent(&store, paymentWebhookEvent{
			ID: fleet.ID(), ReceivedAt: now.Format(time.RFC3339), Channel: meta.Channel,
			AmountFen: meta.AmountFen, Fingerprint: meta.Fingerprint, MatchedID: matchedID,
			Status: "duplicate", Detail: "duplicate payment callback fingerprint",
		})
		if saveErr := f.savePaymentStoreLocked(store); saveErr != nil {
			writeJSON(w, http.StatusInternalServerError, apiResponse{Message: "payment store unavailable"})
			return
		}
		writePaymentJSON(w, http.StatusOK, paymentWebhookResponse{OK: true, Status: "duplicate"})
		return
	}
	matchIndex := -1
	for index := range store.Orders {
		order := store.Orders[index]
		if order.Status == "pending" && order.Channel == meta.Channel && order.PayableFen == meta.AmountFen {
			matchIndex = index
			break
		}
	}
	if matchIndex < 0 {
		appendPaymentWebhookEvent(&store, paymentWebhookEvent{
			ID: fleet.ID(), ReceivedAt: now.Format(time.RFC3339), Channel: meta.Channel,
			AmountFen: meta.AmountFen, Fingerprint: meta.Fingerprint,
			Status: "unmatched", Detail: "no pending order matches channel and amount",
		})
		if saveErr := f.savePaymentStoreLocked(store); saveErr != nil {
			writeJSON(w, http.StatusInternalServerError, apiResponse{Message: "payment store unavailable"})
			return
		}
		writePaymentJSON(w, http.StatusOK, paymentWebhookResponse{OK: true, Status: "unmatched"})
		return
	}
	order := store.Orders[matchIndex]
	event := paymentWebhookEvent{
		ID: fleet.ID(), ReceivedAt: now.Format(time.RFC3339), Channel: meta.Channel,
		AmountFen: meta.AmountFen, Fingerprint: meta.Fingerprint, MatchedID: order.ID,
		Status: "matched", Detail: "matched pending order",
	}
	summary, fulfillErr := f.fulfillPaymentOrderLocked(&store, matchIndex, now, &event)
	if fulfillErr != nil {
		rejected := paymentRejectedEvent(meta, now, "payment fulfillment failed")
		appendPaymentWebhookEvent(&store, rejected)
		if saveErr := f.savePaymentStoreLocked(store); saveErr != nil {
			log.Printf("payment webhook failure save: %v", saveErr)
		}
		log.Printf("payment fulfillment failed: %v", fulfillErr)
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: "payment fulfillment failed"})
		return
	}
	updated := store.Orders[matchIndex]
	writePaymentJSON(w, http.StatusOK, paymentWebhookResponse{
		OK: true, Status: "matched", OrderID: updated.ID, OrderNo: updated.OrderNo,
		FulfillmentSummary: summary,
	})
}

func (a *App) processPaymentHeartbeat(w http.ResponseWriter, r *http.Request) {
	rawBody, err := readPaymentRequestBody(r)
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, apiResponse{Message: err.Error()})
		return
	}
	meta, parseErr := parsePaymentHeartbeatMeta(rawBody, r.Header, r.URL.Query())
	now := a.subscriptionPlanTime()
	f := a.fleet
	f.mu.Lock()
	defer f.mu.Unlock()
	store, err := f.loadPaymentStoreLocked()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: "payment store unavailable"})
		return
	}
	if parseErr != nil {
		writeJSON(w, http.StatusBadRequest, apiResponse{Message: parseErr.Error()})
		return
	}
	if err = verifyPaymentHeartbeatSignature(store.Config.WebhookSecret, meta, rawBody, now); err != nil {
		writeJSON(w, http.StatusUnauthorized, apiResponse{Message: err.Error()})
		return
	}
	store.Listener = paymentListenerStatus{
		LastHeartbeatAt: now.Format(time.RFC3339),
		DeviceName:      meta.DeviceName,
		AppVersion:      meta.AppVersion,
		LastIP:          subscriptionPlanPullIP(r),
		Online:          true,
	}
	if err = f.savePaymentStoreLocked(store); err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: "payment store unavailable"})
		return
	}
	writePaymentJSON(w, http.StatusOK, map[string]any{
		"ok": true, "online": true, "lastHeartbeatAt": store.Listener.LastHeartbeatAt,
	})
}

func findSubscriptionPlanByKey(store subscriptionPlanStore, key string) (subscriptionPlan, bool) {
	for _, plan := range store.Plans {
		if plan.Token == key || plan.Slug != "" && plan.Slug == key {
			return plan, true
		}
	}
	return subscriptionPlan{}, false
}

func normalizePaymentClaimNote(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", errors.New("order note encoding is invalid")
	}
	note := strings.TrimSpace(raw)
	if utf8.RuneCountInString(note) > paymentClaimNoteLimit {
		return "", errors.New("order note must not exceed 200 characters")
	}
	if paymentHasControlChars(note, true) || strings.ContainsAny(note, "<>") {
		return "", errors.New("order note contains invalid characters")
	}
	return note, nil
}

func (a *App) handleSubscriptionPlanPaymentPublic(w http.ResponseWriter, r *http.Request, key, suffix string) {
	rest := strings.TrimPrefix(suffix, "payment/")
	switch {
	case rest == "catalog":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
			return
		}
		a.handlePaymentCatalogPublic(w, r, key)
	case rest == "orders":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
			return
		}
		a.handlePaymentCreateOrderPublic(w, r, key)
	case strings.HasPrefix(rest, "orders/"):
		tail := strings.TrimPrefix(rest, "orders/")
		parts := strings.Split(tail, "/")
		if len(parts) == 1 && parts[0] != "" {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
				return
			}
			a.handlePaymentGetOrderPublic(w, r, key, parts[0])
			return
		}
		if len(parts) == 2 && parts[0] != "" && parts[1] == "claim" {
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", "POST")
				writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
				return
			}
			a.handlePaymentClaimOrderPublic(w, r, key, parts[0])
			return
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (a *App) handlePaymentCatalogPublic(w http.ResponseWriter, r *http.Request, planKey string) {
	f := a.fleet
	now := a.subscriptionPlanTime()
	f.mu.Lock()
	defer f.mu.Unlock()
	planStore, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, apiResponse{Message: "subscription unavailable"})
		return
	}
	plan, ok := findSubscriptionPlanByKey(planStore, planKey)
	if !ok {
		http.NotFound(w, r)
		return
	}
	store, err := f.loadPaymentStoreForUpdateLocked(now)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, apiResponse{Message: "payment store unavailable"})
		return
	}
	response := paymentCatalogResponse{
		Enabled:          false,
		ListenerOnline:   false,
		AllowManualClaim: false,
		Channels:         paymentChannelAvailability{},
		SKUs:             []paymentSKUPublicView{},
		Orders:           []paymentOrderPublicView{},
	}
	if !store.Config.Enabled {
		writePaymentJSON(w, http.StatusOK, response)
		return
	}
	_, _, alipayOK := paymentChannelConfigured(store.Config, "alipay")
	_, _, wechatOK := paymentChannelConfigured(store.Config, "wechat")
	response.Enabled = true
	response.ListenerOnline = paymentListenerOnlineAt(store, now)
	response.AllowManualClaim = store.Config.AllowManualClaim
	response.Channels = paymentChannelAvailability{Alipay: alipayOK, Wechat: wechatOK}
	response.NoticeText = store.Config.NoticeText
	for _, sku := range store.Config.SKUs {
		if !sku.Enabled || !paymentSKUApplicable(sku, plan.ID) {
			continue
		}
		response.SKUs = append(response.SKUs, paymentSKUPublicView{
			ID: sku.ID, Name: sku.Name, Description: sku.Description, Enabled: sku.Enabled, PriceFen: sku.PriceFen,
			Action: sku.Action, AddTrafficGB: sku.AddTrafficGB, ExtendDays: sku.ExtendDays,
		})
	}
	for index := len(store.Orders) - 1; index >= 0 && len(response.Orders) < 20; index-- {
		order := store.Orders[index]
		if order.PlanID == plan.ID {
			response.Orders = append(response.Orders, paymentOrderPublic(order))
		}
	}
	writePaymentJSON(w, http.StatusOK, response)
}

type paymentCreateOrderRequest struct {
	SKUID   string `json:"skuId"`
	Channel string `json:"channel"`
}

func (a *App) handlePaymentCreateOrderPublic(w http.ResponseWriter, r *http.Request, planKey string) {
	var input paymentCreateOrderRequest
	if err := decodeJSON(r, &input); err != nil {
		writeJSON(w, http.StatusBadRequest, apiResponse{Message: "invalid payment order request"})
		return
	}
	f := a.fleet
	now := a.subscriptionPlanTime()
	f.mu.Lock()
	defer f.mu.Unlock()
	planStore, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, apiResponse{Message: "subscription unavailable"})
		return
	}
	plan, ok := findSubscriptionPlanByKey(planStore, planKey)
	if !ok {
		http.NotFound(w, r)
		return
	}
	store, err := f.loadPaymentStoreForUpdateLocked(now)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, apiResponse{Message: "payment store unavailable"})
		return
	}
	order, err := f.createPaymentOrder(&store, plan, input.SKUID, input.Channel, now)
	if err != nil {
		writePaymentAPIError(w, err)
		return
	}
	if err = f.savePaymentStoreLocked(store); err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: "payment store unavailable"})
		return
	}
	response := paymentOrderResponseFor(order, store, true)
	writePaymentJSON(w, http.StatusOK, response)
}

func (a *App) handlePaymentGetOrderPublic(w http.ResponseWriter, r *http.Request, planKey, orderID string) {
	f := a.fleet
	now := a.subscriptionPlanTime()
	f.mu.Lock()
	defer f.mu.Unlock()
	planStore, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, apiResponse{Message: "subscription unavailable"})
		return
	}
	plan, ok := findSubscriptionPlanByKey(planStore, planKey)
	if !ok {
		http.NotFound(w, r)
		return
	}
	store, err := f.loadPaymentStoreForUpdateLocked(now)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, apiResponse{Message: "payment store unavailable"})
		return
	}
	orderIndex := -1
	for index := range store.Orders {
		if store.Orders[index].ID == orderID && store.Orders[index].PlanID == plan.ID {
			orderIndex = index
			break
		}
	}
	if orderIndex < 0 {
		writeJSON(w, http.StatusNotFound, apiResponse{Message: "order not found"})
		return
	}
	order := store.Orders[orderIndex]
	includeQR := order.Status == "pending" || order.Status == "expired" || order.Status == "manual_review"
	writePaymentJSON(w, http.StatusOK, paymentOrderResponseFor(order, store, includeQR))
}

type paymentClaimRequest struct {
	Note string `json:"note"`
}

func (a *App) handlePaymentClaimOrderPublic(w http.ResponseWriter, r *http.Request, planKey, orderID string) {
	var input paymentClaimRequest
	if err := decodeJSON(r, &input); err != nil {
		writeJSON(w, http.StatusBadRequest, apiResponse{Message: "invalid claim request"})
		return
	}
	note, err := normalizePaymentClaimNote(input.Note)
	if err != nil {
		writePaymentAPIError(w, newPaymentHTTPError(http.StatusBadRequest, err.Error()))
		return
	}
	f := a.fleet
	now := a.subscriptionPlanTime()
	f.mu.Lock()
	defer f.mu.Unlock()
	planStore, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, apiResponse{Message: "subscription unavailable"})
		return
	}
	plan, ok := findSubscriptionPlanByKey(planStore, planKey)
	if !ok {
		http.NotFound(w, r)
		return
	}
	store, err := f.loadPaymentStoreForUpdateLocked(now)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, apiResponse{Message: "payment store unavailable"})
		return
	}
	if !store.Config.Enabled {
		writePaymentAPIError(w, newPaymentHTTPError(http.StatusForbidden, "payment disabled"))
		return
	}
	if !store.Config.AllowManualClaim {
		writePaymentAPIError(w, newPaymentHTTPError(http.StatusForbidden, "manual claim is disabled"))
		return
	}
	orderIndex := -1
	for index := range store.Orders {
		if store.Orders[index].ID == orderID && store.Orders[index].PlanID == plan.ID {
			orderIndex = index
			break
		}
	}
	if orderIndex < 0 {
		writeJSON(w, http.StatusNotFound, apiResponse{Message: "order not found"})
		return
	}
	order := &store.Orders[orderIndex]
	if order.Status != "pending" && order.Status != "expired" {
		writePaymentAPIError(w, newPaymentHTTPError(http.StatusConflict, "order cannot be claimed"))
		return
	}
	order.Status = "manual_review"
	order.Note = note
	if err = f.savePaymentStoreLocked(store); err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: "payment store unavailable"})
		return
	}
	writePaymentJSON(w, http.StatusOK, paymentOrderResponseFor(*order, store, false))
}

func renderPaymentRedroidTemplate(config paymentConfig) string {
	redroid := config.Redroid
	normalizePaymentRedroidTemplate(&redroid)
	base := strings.TrimRight(strings.TrimSpace(redroid.PublicWebhookBase), "/")
	if base == "" {
		base = "https://<UNIFIEDPROXY_PUBLIC_BASE>"
	}
	nasHost := strings.TrimSpace(redroid.NASHost)
	if nasHost == "" {
		nasHost = "<NAS_HOST>"
	}
	personalURL := base + "/api/payments/webhook/personal"
	heartbeatURL := base + "/api/payments/webhook/heartbeat"

	var builder strings.Builder
	builder.WriteString("# UnifiedProxy NAS Redroid payment listener template\n")
	builder.WriteString("# Generated text only: UnifiedProxy does not connect to the NAS or start/restart Docker containers.\n")
	fmt.Fprintf(&builder, "# NAS host (display only): %s\n", nasHost)
	fmt.Fprintf(&builder, "# Listener app: %s\n\n", redroid.ListenerApp)
	builder.WriteString("services:\n")
	builder.WriteString("  unifiedproxy-redroid:\n")
	fmt.Fprintf(&builder, "    image: %q\n", redroid.AndroidImage)
	fmt.Fprintf(&builder, "    container_name: %q\n", redroid.ContainerName)
	builder.WriteString("    privileged: true\n")
	builder.WriteString("    restart: \"no\"\n")
	builder.WriteString("    tmpfs:\n")
	builder.WriteString("      - /dev/shm\n")
	builder.WriteString("    volumes:\n")
	builder.WriteString("      - \"./unifiedproxy-redroid-data:/data\"\n")
	builder.WriteString("    ports:\n")
	builder.WriteString("      - \"5555:5555\"\n")
	builder.WriteString("    environment:\n")
	fmt.Fprintf(&builder, "      UNIFIEDPROXY_NAS_HOST: %q\n", nasHost)
	fmt.Fprintf(&builder, "      UNIFIEDPROXY_PUBLIC_WEBHOOK_BASE: %q\n", base)
	fmt.Fprintf(&builder, "      UNIFIEDPROXY_PAYMENT_WEBHOOK: %q\n", personalURL)
	fmt.Fprintf(&builder, "      UNIFIEDPROXY_PAYMENT_HEARTBEAT: %q\n", heartbeatURL)
	fmt.Fprintf(&builder, "      UNIFIEDPROXY_LISTENER_APP: %q\n", redroid.ListenerApp)
	builder.WriteString("      UNIFIEDPROXY_WEBHOOK_SECRET: \"<paste WebhookSecret from payment config>\"\n")
	builder.WriteString("      UNIFIEDPROXY_REDROID_AUTOSTART: \"false\"\n")
	builder.WriteString("    command:\n")
	builder.WriteString("      - \"androidboot.redroid_width=1080\"\n")
	builder.WriteString("      - \"androidboot.redroid_height=1920\"\n\n")

	builder.WriteString("# MacroDroid / Tasker / custom webhook example (HMAC-SHA256)\n")
	builder.WriteString("# X-UP-Signature = hex(HMAC-SHA256(WebhookSecret, X-UP-Timestamp + \".\" + rawBody))\n")
	fmt.Fprintf(&builder, "export UNIFIEDPROXY_WEBHOOK=%q\n", personalURL)
	builder.WriteString("export UNIFIEDPROXY_WEBHOOK_SECRET='<paste WebhookSecret from payment config>'\n")
	builder.WriteString("BODY='{\"channel\":\"alipay\",\"amount\":\"9.99\",\"fingerprint\":\"nas-alipay-0001\",\"rawText\":\"manual test\"}'\n")
	builder.WriteString("TS=$(date +%s)\n")
	builder.WriteString("SIG=$(printf '%s' \"$TS.$BODY\" | openssl dgst -sha256 -hmac \"$UNIFIEDPROXY_WEBHOOK_SECRET\" -hex | awk '{print $NF}')\n")
	builder.WriteString("curl -sS -X POST \"$UNIFIEDPROXY_WEBHOOK\" -H 'Content-Type: application/json' -H \"X-UP-Timestamp: $TS\" -H \"X-UP-Signature: $SIG\" --data \"$BODY\"\n\n")

	builder.WriteString("# VMQ compatible form example\n")
	builder.WriteString("# type=1 (WeChat) or 2 (Alipay), price=9.99, t=Unix seconds or milliseconds\n")
	builder.WriteString("# sign=hex(SHA-256(type+price+t+secret)) or hex(HMAC-SHA256(secret, type+price+t))\n")
	fmt.Fprintf(&builder, "# POST %s\n\n", personalURL)

	builder.WriteString("# Heartbeat example (same signature scheme)\n")
	fmt.Fprintf(&builder, "export UNIFIEDPROXY_HEARTBEAT=%q\n", heartbeatURL)
	builder.WriteString("HB='{\"deviceName\":\"redroid-nas\",\"appVersion\":\"vmq-1.0\"}'\n")
	builder.WriteString("HB_TS=$(date +%s)\n")
	builder.WriteString("HB_SIG=$(printf '%s' \"$HB_TS.$HB\" | openssl dgst -sha256 -hmac \"$UNIFIEDPROXY_WEBHOOK_SECRET\" -hex | awk '{print $NF}')\n")
	builder.WriteString("curl -sS -X POST \"$UNIFIEDPROXY_HEARTBEAT\" -H 'Content-Type: application/json' -H \"X-UP-Timestamp: $HB_TS\" -H \"X-UP-Signature: $HB_SIG\" --data \"$HB\"\n")
	return builder.String()
}

type paymentConfigUpdateEnvelope struct {
	paymentConfig
	Config          *paymentConfig `json:"config,omitempty"`
	RedroidTemplate string         `json:"redroidTemplate,omitempty"`
	Template        string         `json:"template,omitempty"`
}

type paymentConfigPresence struct {
	fields  map[string]bool
	redroid map[string]bool
}

func decodePaymentConfigUpdateRequest(r *http.Request) (paymentConfig, paymentConfigPresence, error) {
	presence := paymentConfigPresence{fields: map[string]bool{}, redroid: map[string]bool{}}
	if r.Body == nil {
		return paymentConfig{}, presence, errors.New("invalid payment config")
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20+1))
	if err != nil {
		return paymentConfig{}, presence, errors.New("invalid payment config")
	}
	if len(raw) > 2<<20 {
		return paymentConfig{}, presence, errors.New("payment config too large")
	}
	var envelope paymentConfigUpdateEnvelope
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&envelope); err != nil {
		return paymentConfig{}, presence, errors.New("invalid payment config")
	}
	var top map[string]json.RawMessage
	if err = json.Unmarshal(raw, &top); err != nil {
		return paymentConfig{}, presence, errors.New("invalid payment config")
	}
	object := top
	if configRaw, ok := top["config"]; ok && !bytes.Equal(bytes.TrimSpace(configRaw), []byte("null")) {
		var nested map[string]json.RawMessage
		if err = json.Unmarshal(configRaw, &nested); err != nil {
			return paymentConfig{}, presence, errors.New("invalid payment config")
		}
		object = nested
	}
	for key := range object {
		presence.fields[key] = true
	}
	if redroidRaw, ok := object["redroid"]; ok && !bytes.Equal(bytes.TrimSpace(redroidRaw), []byte("null")) {
		var nested map[string]json.RawMessage
		if err = json.Unmarshal(redroidRaw, &nested); err == nil {
			for key := range nested {
				presence.redroid[key] = true
			}
		}
	}
	config := envelope.paymentConfig
	if envelope.Config != nil {
		config = *envelope.Config
	}
	return config, presence, nil
}

func mergePaymentConfigPresence(config *paymentConfig, existing paymentConfig, presence paymentConfigPresence) {
	if !presence.fields["enabled"] {
		config.Enabled = existing.Enabled
	}
	if !presence.fields["listenerMode"] {
		config.ListenerMode = existing.ListenerMode
	}
	if !presence.fields["webhookSecret"] || strings.TrimSpace(config.WebhookSecret) == "" {
		config.WebhookSecret = existing.WebhookSecret
	}
	if !presence.fields["orderTTLSeconds"] {
		config.OrderTTLSeconds = existing.OrderTTLSeconds
	}
	if !presence.fields["maxOffsetFen"] {
		config.MaxOffsetFen = existing.MaxOffsetFen
	}
	if !presence.fields["allowManualClaim"] {
		config.AllowManualClaim = existing.AllowManualClaim
	}
	if !presence.fields["heartbeatTimeoutSec"] {
		config.HeartbeatTimeoutSec = existing.HeartbeatTimeoutSec
	}
	if !presence.fields["alipayEnabled"] {
		config.AlipayEnabled = existing.AlipayEnabled
	}
	if !presence.fields["alipayQRContent"] {
		config.AlipayQRContent = existing.AlipayQRContent
	}
	if !presence.fields["alipayQRImage"] {
		config.AlipayQRImage = existing.AlipayQRImage
	}
	if !presence.fields["wechatEnabled"] {
		config.WechatEnabled = existing.WechatEnabled
	}
	if !presence.fields["wechatQRContent"] {
		config.WechatQRContent = existing.WechatQRContent
	}
	if !presence.fields["wechatQRImage"] {
		config.WechatQRImage = existing.WechatQRImage
	}
	if !presence.fields["noticeText"] {
		config.NoticeText = existing.NoticeText
	}
	if !presence.fields["redroid"] {
		config.Redroid = existing.Redroid
	} else {
		if !presence.redroid["nasHost"] {
			config.Redroid.NASHost = existing.Redroid.NASHost
		}
		if !presence.redroid["containerName"] {
			config.Redroid.ContainerName = existing.Redroid.ContainerName
		}
		if !presence.redroid["androidImage"] {
			config.Redroid.AndroidImage = existing.Redroid.AndroidImage
		}
		if !presence.redroid["listenerApp"] {
			config.Redroid.ListenerApp = existing.Redroid.ListenerApp
		}
		if !presence.redroid["publicWebhookBase"] {
			config.Redroid.PublicWebhookBase = existing.Redroid.PublicWebhookBase
		}
		if !presence.redroid["autoStart"] {
			config.Redroid.AutoStart = existing.Redroid.AutoStart
		}
	}
	if !presence.fields["skus"] {
		config.SKUs = append([]paymentSKU(nil), existing.SKUs...)
	}
}

func paymentAdminConfigResponse(store paymentStore) paymentConfigResponse {
	return paymentConfigResponse{
		paymentConfig:   store.Config,
		RedroidTemplate: renderPaymentRedroidTemplate(store.Config),
	}
}

func (a *App) handleFleetPayments(w http.ResponseWriter, r *http.Request, path string) {
	switch path {
	case "payments/config":
		a.handlePaymentConfigAdmin(w, r)
	case "payments/rotate-secret":
		a.handlePaymentRotateSecretAdmin(w, r)
	case "payments/orders":
		a.handlePaymentOrdersAdmin(w, r)
	case "payments/test-simulate":
		a.handlePaymentTestSimulateAdmin(w, r)
	default:
		parts := strings.Split(path, "/")
		if len(parts) == 4 && parts[0] == "payments" && parts[1] == "orders" && parts[2] != "" {
			switch parts[3] {
			case "approve":
				a.handlePaymentApproveAdmin(w, r, parts[2])
				return
			case "cancel":
				a.handlePaymentCancelAdmin(w, r, parts[2])
				return
			}
		}
		http.NotFound(w, r)
	}
}

func (a *App) handlePaymentConfigAdmin(w http.ResponseWriter, r *http.Request) {
	f := a.fleet
	switch r.Method {
	case http.MethodGet:
		f.mu.Lock()
		store, err := f.loadPaymentStoreLocked()
		f.mu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: paymentAdminConfigResponse(store)})
	case http.MethodPut:
		config, presence, err := decodePaymentConfigUpdateRequest(r)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, apiResponse{Message: "invalid payment config"})
			return
		}
		f.mu.Lock()
		store, err := f.loadPaymentStoreLocked()
		if err != nil {
			f.mu.Unlock()
			writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
			return
		}
		mergePaymentConfigPresence(&config, store.Config, presence)
		if err = validatePaymentConfig(&config, store.Config); err != nil {
			f.mu.Unlock()
			writePaymentAPIError(w, newPaymentHTTPError(http.StatusBadRequest, err.Error()))
			return
		}
		store.Config = config
		if err = f.savePaymentStoreLocked(store); err != nil {
			f.mu.Unlock()
			writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
			return
		}
		response := paymentAdminConfigResponse(store)
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: response})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
	}
}

func (a *App) handlePaymentRotateSecretAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	f := a.fleet
	f.mu.Lock()
	store, err := f.loadPaymentStoreLocked()
	if err == nil {
		secret, secretErr := generatePaymentWebhookSecret()
		if secretErr != nil {
			err = secretErr
		} else {
			store.Config.WebhookSecret = secret
			err = f.savePaymentStoreLocked(store)
		}
	}
	f.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: paymentAdminConfigResponse(store)})
}

func (a *App) handlePaymentOrdersAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	f := a.fleet
	now := a.subscriptionPlanTime()
	f.mu.Lock()
	store, err := f.loadPaymentStoreForUpdateLocked(now)
	f.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
		return
	}
	orders := make([]paymentOrder, 0, len(store.Orders))
	for index := len(store.Orders) - 1; index >= 0; index-- {
		orders = append(orders, store.Orders[index])
	}
	events := make([]paymentWebhookEvent, 0, len(store.WebhookEvents))
	for index := len(store.WebhookEvents) - 1; index >= 0; index-- {
		events = append(events, store.WebhookEvents[index])
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: paymentOrdersResponse{
		Orders: orders, Listener: paymentListenerStatusAt(store, now), WebhookEvents: events,
	}})
}

func (a *App) handlePaymentApproveAdmin(w http.ResponseWriter, r *http.Request, orderID string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	f := a.fleet
	now := a.subscriptionPlanTime()
	f.mu.Lock()
	defer f.mu.Unlock()
	store, err := f.loadPaymentStoreForUpdateLocked(now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
		return
	}
	index := findPaymentOrderIndex(&store, orderID)
	if index < 0 {
		writeJSON(w, http.StatusNotFound, apiResponse{Message: "order not found"})
		return
	}
	order := store.Orders[index]
	if order.Status == "fulfilled" {
		writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: order})
		return
	}
	switch order.Status {
	case "pending", "manual_review", "expired", "paid":
	default:
		writePaymentAPIError(w, newPaymentHTTPError(http.StatusConflict, "order cannot be approved"))
		return
	}
	if _, err = f.fulfillPaymentOrderLocked(&store, index, now, nil); err != nil {
		writePaymentAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: store.Orders[index]})
}

func (a *App) handlePaymentCancelAdmin(w http.ResponseWriter, r *http.Request, orderID string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	f := a.fleet
	now := a.subscriptionPlanTime()
	f.mu.Lock()
	defer f.mu.Unlock()
	store, err := f.loadPaymentStoreForUpdateLocked(now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
		return
	}
	index := findPaymentOrderIndex(&store, orderID)
	if index < 0 {
		writeJSON(w, http.StatusNotFound, apiResponse{Message: "order not found"})
		return
	}
	order := &store.Orders[index]
	if order.Status == "cancelled" {
		writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: *order})
		return
	}
	if order.Status == "paid" || order.Status == "fulfilled" {
		writePaymentAPIError(w, newPaymentHTTPError(http.StatusConflict, "order cannot be cancelled"))
		return
	}
	order.Status = "cancelled"
	if err = f.savePaymentStoreLocked(store); err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: *order})
}

type paymentTestSimulateRequest struct {
	OrderID     string `json:"orderId,omitempty"`
	Channel     string `json:"channel,omitempty"`
	AmountFen   *int64 `json:"amountFen,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	RawText     string `json:"rawText,omitempty"`
}

func (a *App) handlePaymentTestSimulateAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	var input paymentTestSimulateRequest
	if err := decodeJSON(r, &input); err != nil {
		writeJSON(w, http.StatusBadRequest, apiResponse{Message: "invalid simulate request"})
		return
	}
	f := a.fleet
	now := a.subscriptionPlanTime()
	f.mu.Lock()
	store, err := f.loadPaymentStoreLocked()
	if err != nil {
		f.mu.Unlock()
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
		return
	}
	channel := normalizePaymentChannel(input.Channel)
	amountFen := int64(0)
	fingerprint := strings.TrimSpace(input.Fingerprint)
	if input.OrderID != "" {
		index := findPaymentOrderIndex(&store, input.OrderID)
		if index < 0 {
			f.mu.Unlock()
			writeJSON(w, http.StatusNotFound, apiResponse{Message: "order not found"})
			return
		}
		order := store.Orders[index]
		if channel != "" && channel != order.Channel {
			f.mu.Unlock()
			writePaymentAPIError(w, newPaymentHTTPError(http.StatusBadRequest, "channel does not match order"))
			return
		}
		if input.AmountFen != nil && *input.AmountFen != order.PayableFen {
			f.mu.Unlock()
			writePaymentAPIError(w, newPaymentHTTPError(http.StatusBadRequest, "amount does not match order"))
			return
		}
		channel = order.Channel
		amountFen = order.PayableFen
		if fingerprint == "" {
			fingerprint = "sim-" + order.ID
		}
	} else {
		if channel == "" || input.AmountFen == nil || *input.AmountFen <= 0 {
			f.mu.Unlock()
			writePaymentAPIError(w, newPaymentHTTPError(http.StatusBadRequest, "orderId or channel + amountFen is required"))
			return
		}
		amountFen = *input.AmountFen
		if fingerprint == "" {
			fingerprint = "sim-" + fleet.ID()
		}
	}
	fingerprint, err = normalizePaymentFingerprint(fingerprint)
	if err != nil {
		f.mu.Unlock()
		writePaymentAPIError(w, newPaymentHTTPError(http.StatusBadRequest, err.Error()))
		return
	}
	secret := store.Config.WebhookSecret
	f.mu.Unlock()

	body, err := json.Marshal(struct {
		Channel     string `json:"channel"`
		AmountFen   int64  `json:"amountFen"`
		Fingerprint string `json:"fingerprint"`
		RawText     string `json:"rawText,omitempty"`
	}{
		Channel: channel, AmountFen: amountFen, Fingerprint: fingerprint, RawText: strings.TrimSpace(input.RawText),
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
		return
	}
	timestamp := strconv.FormatInt(now.Unix(), 10)
	signature := hex.EncodeToString(paymentHMACSHA256(secret, []byte(timestamp+"."+string(body))))
	request, err := http.NewRequest(http.MethodPost, "/api/payments/webhook/personal", bytes.NewReader(body))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
		return
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-UP-Timestamp", timestamp)
	request.Header.Set("X-UP-Signature", signature)
	request.RemoteAddr = "127.0.0.1:0"
	captured := &captureResponse{header: make(http.Header)}
	a.processPaymentPersonalWebhook(captured, request, false)
	if captured.code == 0 {
		captured.code = http.StatusOK
	}
	var result map[string]any
	if err = json.Unmarshal(captured.body.Bytes(), &result); err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: "invalid webhook simulation response"})
		return
	}
	if captured.code >= 300 {
		message, _ := result["message"].(string)
		if message == "" {
			message = "payment simulation failed"
		}
		writeJSON(w, captured.code, apiResponse{Message: message})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: result})
}

func (a *App) withPaymentWebhooks(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/payments/webhook/personal" && r.URL.Path != "/api/payments/webhook/heartbeat" {
			next.ServeHTTP(w, r)
			return
		}
		if a.fleet == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
			return
		}
		if r.URL.Path == "/api/payments/webhook/heartbeat" {
			a.processPaymentHeartbeat(w, r)
			return
		}
		a.processPaymentPersonalWebhook(w, r, true)
	})
}
