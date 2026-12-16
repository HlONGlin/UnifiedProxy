package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hlonglin/unifiedproxy/internal/control"
	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

const subscriptionPlanFile = "subscription-plans.json"
const subscriptionPlanPrefix = "/api/subscription-plans/"
const subscriptionPortalPrefix = "/p/"

const (
	subscriptionPlanMaxMessages       = 50
	subscriptionPlanMaxDailyUsageDays = 30
	subscriptionMessageRateLimit      = 5
	subscriptionMessageRateWindow     = time.Minute
	subscriptionPullAuditInterval     = 30 * time.Second
	subscriptionPortalMaxImageBytes   = 350000
)

var subscriptionPlanSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,31}$`)

type subscriptionPlanSupport struct {
	Mode           string `json:"mode,omitempty"` // "inherit" | "custom" | "disabled"
	Title          string `json:"title,omitempty"`
	ContactText    string `json:"contactText,omitempty"`
	LinkURL        string `json:"linkURL,omitempty"`
	QRText         string `json:"qrText,omitempty"`         // 前端可用 QRious 渲染的二维码文本/链接
	QRImageDataURL string `json:"qrImageDataURL,omitempty"` // 可选图片 data:image/(png|jpeg|webp);base64,... 上限 256KB
	Hours          string `json:"hours,omitempty"`
	AllowMessages  bool   `json:"allowMessages,omitempty"`
}

type subscriptionPlanPortal struct {
	PageTitle          string `json:"pageTitle,omitempty"`
	Announcement       string `json:"announcement,omitempty"`
	ShowNodes          *bool  `json:"showNodes,omitempty"`
	ShowUsageChart     *bool  `json:"showUsageChart,omitempty"`
	ShowSpeedLimit     *bool  `json:"showSpeedLimit,omitempty"`
	ShowResetCountdown *bool  `json:"showResetCountdown,omitempty"`
	ShowPayment        *bool  `json:"showPayment,omitempty"`
	ShowClientGuides   *bool  `json:"showClientGuides,omitempty"`
	CustomFooter       string `json:"customFooter,omitempty"`
}

type subscriptionPlanDefaults struct {
	PortalPrefix string                  `json:"portalPrefix,omitempty"` // 默认 "/p/"，兼容 "/api/subscription-plans/"
	Support      subscriptionPlanSupport `json:"support,omitempty"`
	Portal       subscriptionPlanPortal  `json:"portal,omitempty"`
}

type subscriptionPlanDailyUsage struct {
	Date string `json:"date"`
	Up   uint64 `json:"up"`
	Down uint64 `json:"down"`
}

type subscriptionPlanPullEvent struct {
	At   string `json:"at"`
	IP   string `json:"ip,omitempty"`
	UA   string `json:"ua,omitempty"`
	Path string `json:"path,omitempty"`
	seq  uint64
}

type subscriptionPlanPullAudit struct {
	PullCount  uint64                      `json:"pullCount,omitempty"`
	LastPullAt string                      `json:"lastPullAt,omitempty"`
	LastIP     string                      `json:"lastIP,omitempty"`
	LastUA     string                      `json:"lastUA,omitempty"`
	Recent     []subscriptionPlanPullEvent `json:"recent,omitempty"`
}

type subscriptionPlanMessage struct {
	ID        string `json:"id"`
	Sender    string `json:"sender"`
	Content   string `json:"content"`
	CreatedAt string `json:"createdAt"`
}

type subscriptionPlanMember struct {
	NodeID    string `json:"nodeId"`
	InboundID string `json:"inboundId"`
	ClientID  string `json:"clientId"`
}

type subscriptionPlanInput struct {
	Name           string                   `json:"name"`
	Enabled        bool                     `json:"enabled"`
	TrafficLimit   uint64                   `json:"trafficLimit"`
	ExpiryTime     int64                    `json:"expiryTime"`
	SpeedLimit     int                      `json:"speedLimit"`
	ResetPeriod    string                   `json:"resetPeriod"`
	Members        []subscriptionPlanMember `json:"members"`
	CustomerName   string                   `json:"customerName,omitempty"`
	CustomerNote   string                   `json:"customerNote,omitempty"`
	Tags           []string                 `json:"tags,omitempty"`
	Slug           string                   `json:"slug,omitempty"`
	SpeedLimitUp   int                      `json:"speedLimitUp,omitempty"`
	SpeedLimitDown int                      `json:"speedLimitDown,omitempty"`
	SpeedLimitMode string                   `json:"speedLimitMode,omitempty"`
	Support        *subscriptionPlanSupport `json:"support,omitempty"`
	Portal         *subscriptionPlanPortal  `json:"portal,omitempty"`
}

type subscriptionPlanCounters struct {
	Up     uint64 `json:"up"`
	Down   uint64 `json:"down"`
	Legacy uint64 `json:"legacy,omitempty"`
}

type subscriptionPlan struct {
	subscriptionPlanInput
	ID               string                              `json:"id"`
	Token            string                              `json:"token"`
	LastTrafficReset time.Time                           `json:"lastTrafficReset"`
	Uploaded         uint64                              `json:"uploaded"`
	Downloaded       uint64                              `json:"downloaded"`
	LegacyCombined   uint64                              `json:"legacyCombined,omitempty"`
	Samples          map[string]subscriptionPlanCounters `json:"samples,omitempty"`
	DailyUsage       []subscriptionPlanDailyUsage        `json:"dailyUsage,omitempty"`
	PullAudit        subscriptionPlanPullAudit           `json:"pullAudit,omitempty"`
	Messages         []subscriptionPlanMessage           `json:"messages,omitempty"`
}

type subscriptionPlanStore struct {
	Plans       []subscriptionPlan       `json:"plans"`
	PolicyNodes []string                 `json:"policyNodes,omitempty"`
	Defaults    subscriptionPlanDefaults `json:"defaults,omitempty"`
}

type subscriptionPlanNode struct {
	subscriptionPlanMember
	NodeName    string `json:"nodeName"`
	Address     string `json:"address"`
	InboundName string `json:"inboundName"`
	Type        string `json:"type"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	PlanID      string `json:"planId,omitempty"`
	SpeedLimit  bool   `json:"supportsSpeedLimit"`
}

type subscriptionPlanView struct {
	subscriptionPlanInput
	ID              string                       `json:"id"`
	CustomerName    string                       `json:"customerName,omitempty"`
	Tags            []string                     `json:"tags,omitempty"`
	Slug            string                       `json:"slug,omitempty"`
	PortalURL       string                       `json:"portalURL"`
	PortalClashURL  string                       `json:"portalClashURL"`
	PageURL         string                       `json:"pageURL"`
	ClashURL        string                       `json:"clashURL"`
	SpeedLimitUp    int                          `json:"speedLimitUp"`
	SpeedLimitDown  int                          `json:"speedLimitDown"`
	SpeedLimitMode  string                       `json:"speedLimitMode"`
	NextResetAt     int64                        `json:"nextResetAt"`
	DailyUsage      []subscriptionPlanDailyUsage `json:"dailyUsage,omitempty"`
	PullCount       uint64                       `json:"pullCount"`
	LastPullAt      string                       `json:"lastPullAt,omitempty"`
	UnreadMessages  int                          `json:"unreadMessages"`
	Messages        []subscriptionPlanMessage    `json:"messages,omitempty"`
	Support         subscriptionPlanSupport      `json:"support"`
	Portal          subscriptionPlanPortal       `json:"portal"`
	SupportOverride *subscriptionPlanSupport     `json:"supportOverride,omitempty"`
	PortalOverride  *subscriptionPlanPortal      `json:"portalOverride,omitempty"`
	Uploaded        uint64                       `json:"uploaded"`
	Downloaded      uint64                       `json:"downloaded"`
	LegacyCombined  uint64                       `json:"legacyCombined"`
	Suspended       bool                         `json:"suspended"`
	Expired         bool                         `json:"expired"`
	PendingNodes    int                          `json:"pendingNodes"`
}

func loadSubscriptionPlans(dir string) (subscriptionPlanStore, error) {
	var store subscriptionPlanStore
	err := fleet.ReadJSON(filepath.Join(dir, subscriptionPlanFile), &store)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return store, err
}

func (f *fleetConsole) saveSubscriptionPlans(store subscriptionPlanStore) error {
	return fleet.WriteJSON(filepath.Join(f.dataDir, subscriptionPlanFile), store)
}

func (member subscriptionPlanMember) key() string {
	return member.NodeID + "\x1f" + member.InboundID + "\x1f" + member.ClientID
}

func (member subscriptionPlanMember) usageKey() string {
	return member.InboundID + ":" + member.ClientID
}

func validSubscriptionSlug(slug string) bool {
	return subscriptionPlanSlugPattern.MatchString(slug) && !validSubscriptionToken(slug)
}

func normalizeSubscriptionPortalPrefix(value string) (string, error) {
	prefix := strings.TrimSpace(value)
	switch strings.TrimSuffix(prefix, "/") {
	case "", "/p":
		return subscriptionPortalPrefix, nil
	case strings.TrimSuffix(subscriptionPlanPrefix, "/"):
		return subscriptionPlanPrefix, nil
	default:
		return "", errors.New("门户路径前缀仅支持 /p/ 或 /api/subscription-plans/")
	}
}

func configuredSubscriptionPlanSupport(support subscriptionPlanSupport) bool {
	return support.Title != "" || support.ContactText != "" || support.LinkURL != "" ||
		support.QRText != "" || support.QRImageDataURL != "" || support.Hours != "" || support.AllowMessages
}

func validateSubscriptionPlanSupportURL(value string) error {
	if value == "" {
		return nil
	}
	if len(value) > 2048 {
		return errors.New("客服链接过长")
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return errors.New("客服链接包含无效控制字符")
		}
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return errors.New("客服链接无效")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		if parsed.Host == "" {
			return errors.New("客服链接必须包含主机名")
		}
	case "mailto":
		if parsed.Opaque == "" && parsed.Path == "" {
			return errors.New("mailto 链接缺少收件人")
		}
	case "tg":
		if !strings.HasPrefix(strings.ToLower(value), "tg://") {
			return errors.New("tg 链接必须以 tg:// 开头")
		}
		if parsed.Host == "" && parsed.Path == "" && parsed.Opaque == "" {
			return errors.New("tg 链接缺少目标")
		}
	default:
		return errors.New("客服链接仅支持 http://、https://、mailto: 或 tg://")
	}
	return nil
}

func validateSubscriptionPlanQRImage(value string) error {
	if value == "" {
		return nil
	}
	if len(value) > subscriptionPortalMaxImageBytes {
		return errors.New("客服二维码图片不得超过 350000 字节")
	}
	prefixes := []string{
		"data:image/png;base64,",
		"data:image/jpeg;base64,",
		"data:image/webp;base64,",
	}
	matched := ""
	for _, prefix := range prefixes {
		if strings.HasPrefix(value, prefix) {
			matched = prefix
			break
		}
	}
	if matched == "" {
		return errors.New("客服二维码图片仅支持 png、jpeg 或 webp base64 data URL")
	}
	payload := value[len(matched):]
	if payload == "" || strings.ContainsAny(payload, " \t\r\n") {
		return errors.New("客服二维码图片 base64 数据无效")
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(payload)
	}
	if err != nil || len(decoded) == 0 {
		return errors.New("客服二维码图片 base64 数据无效")
	}
	return nil
}

func (support *subscriptionPlanSupport) validate(global bool) error {
	if support == nil {
		return nil
	}
	support.Mode = strings.ToLower(strings.TrimSpace(support.Mode))
	support.Title = strings.TrimSpace(support.Title)
	support.ContactText = strings.TrimSpace(support.ContactText)
	support.LinkURL = strings.TrimSpace(support.LinkURL)
	support.QRText = strings.TrimSpace(support.QRText)
	support.QRImageDataURL = strings.TrimSpace(support.QRImageDataURL)
	support.Hours = strings.TrimSpace(support.Hours)
	switch support.Mode {
	case "inherit", "custom", "disabled":
	case "":
		if configuredSubscriptionPlanSupport(*support) {
			support.Mode = "custom"
		} else if !global {
			support.Mode = "inherit"
		}
	default:
		return errors.New("客服模式仅支持 inherit、custom 或 disabled")
	}
	if utf8.RuneCountInString(support.Title) > 160 {
		return errors.New("客服标题不得超过 160 个字符")
	}
	if utf8.RuneCountInString(support.ContactText) > 4000 {
		return errors.New("客服说明不得超过 4000 个字符")
	}
	if utf8.RuneCountInString(support.Hours) > 200 {
		return errors.New("客服时间不得超过 200 个字符")
	}
	if utf8.RuneCountInString(support.QRText) > 4096 {
		return errors.New("客服二维码文本不得超过 4096 个字符")
	}
	if err := validateSubscriptionPlanSupportURL(support.LinkURL); err != nil {
		return err
	}
	if err := validateSubscriptionPlanQRImage(support.QRImageDataURL); err != nil {
		return err
	}
	return nil
}

func (portal *subscriptionPlanPortal) validate() error {
	if portal == nil {
		return nil
	}
	portal.PageTitle = strings.TrimSpace(portal.PageTitle)
	portal.Announcement = strings.TrimSpace(portal.Announcement)
	portal.CustomFooter = strings.TrimSpace(portal.CustomFooter)
	if utf8.RuneCountInString(portal.PageTitle) > 200 {
		return errors.New("门户标题不得超过 200 个字符")
	}
	if utf8.RuneCountInString(portal.Announcement) > 8000 {
		return errors.New("门户公告不得超过 8000 个字符")
	}
	if utf8.RuneCountInString(portal.CustomFooter) > 4000 {
		return errors.New("门户页脚不得超过 4000 个字符")
	}
	return nil
}

func (defaults *subscriptionPlanDefaults) validate() error {
	prefix, err := normalizeSubscriptionPortalPrefix(defaults.PortalPrefix)
	if err != nil {
		return err
	}
	defaults.PortalPrefix = prefix
	if err = defaults.Support.validate(true); err != nil {
		return err
	}
	if defaults.Support.Mode == "" && configuredSubscriptionPlanSupport(defaults.Support) {
		defaults.Support.Mode = "custom"
	}
	if err = defaults.Portal.validate(); err != nil {
		return err
	}
	return nil
}

func normalizedSubscriptionPlanDefaults(defaults subscriptionPlanDefaults) subscriptionPlanDefaults {
	prefix, err := normalizeSubscriptionPortalPrefix(defaults.PortalPrefix)
	if err != nil {
		prefix = subscriptionPortalPrefix
	}
	defaults.PortalPrefix = prefix
	return defaults
}

func effectiveSubscriptionPlanSupport(plan subscriptionPlan, defaults subscriptionPlanSupport) subscriptionPlanSupport {
	if plan.Support == nil {
		return effectiveDefaultSubscriptionPlanSupport(defaults)
	}
	switch strings.ToLower(strings.TrimSpace(plan.Support.Mode)) {
	case "", "inherit":
		return effectiveDefaultSubscriptionPlanSupport(defaults)
	case "disabled":
		return subscriptionPlanSupport{Mode: "disabled"}
	default:
		resolved := *plan.Support
		resolved.Mode = "custom"
		return resolved
	}
}

func effectiveDefaultSubscriptionPlanSupport(defaults subscriptionPlanSupport) subscriptionPlanSupport {
	if strings.EqualFold(strings.TrimSpace(defaults.Mode), "disabled") {
		return subscriptionPlanSupport{Mode: "disabled"}
	}
	resolved := defaults
	resolved.Mode = "inherit"
	return resolved
}

func effectiveSubscriptionPlanPortal(plan subscriptionPlan, defaults subscriptionPlanPortal) subscriptionPlanPortal {
	resolved := defaults
	if plan.Portal == nil {
		return resolved
	}
	if value := strings.TrimSpace(plan.Portal.PageTitle); value != "" {
		resolved.PageTitle = value
	}
	if value := strings.TrimSpace(plan.Portal.Announcement); value != "" {
		resolved.Announcement = value
	}
	if value := strings.TrimSpace(plan.Portal.CustomFooter); value != "" {
		resolved.CustomFooter = value
	}
	if plan.Portal.ShowNodes != nil {
		resolved.ShowNodes = boolPointer(*plan.Portal.ShowNodes)
	}
	if plan.Portal.ShowUsageChart != nil {
		resolved.ShowUsageChart = boolPointer(*plan.Portal.ShowUsageChart)
	}
	if plan.Portal.ShowSpeedLimit != nil {
		resolved.ShowSpeedLimit = boolPointer(*plan.Portal.ShowSpeedLimit)
	}
	if plan.Portal.ShowResetCountdown != nil {
		resolved.ShowResetCountdown = boolPointer(*plan.Portal.ShowResetCountdown)
	}
	if plan.Portal.ShowPayment != nil {
		resolved.ShowPayment = boolPointer(*plan.Portal.ShowPayment)
	}
	if plan.Portal.ShowClientGuides != nil {
		resolved.ShowClientGuides = boolPointer(*plan.Portal.ShowClientGuides)
	}
	return resolved
}

func boolPointer(value bool) *bool {
	return &value
}

func (input subscriptionPlanInput) effectiveUpMbps() int {
	if input.SpeedLimitUp > 0 {
		return input.SpeedLimitUp
	}
	if input.SpeedLimit > 0 {
		return input.SpeedLimit
	}
	return 0
}

func (input subscriptionPlanInput) effectiveDownMbps() int {
	if input.SpeedLimitDown > 0 {
		return input.SpeedLimitDown
	}
	if input.SpeedLimit > 0 {
		return input.SpeedLimit
	}
	return 0
}

func (input subscriptionPlanInput) effectiveSpeedLimitMode() string {
	if strings.EqualFold(strings.TrimSpace(input.SpeedLimitMode), "per-conn") {
		return "per-conn"
	}
	return "total"
}

func (input subscriptionPlanInput) hasRateLimit() bool {
	return input.effectiveUpMbps() > 0 || input.effectiveDownMbps() > 0
}

func (input *subscriptionPlanInput) validate() error {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || utf8.RuneCountInString(input.Name) > 80 {
		return errors.New("方案名称须为 1 至 80 个字符")
	}
	if input.ResetPeriod == "" {
		input.ResetPeriod = "never"
	}
	switch input.ResetPeriod {
	case "never", "hourly", "daily", "weekly", "monthly":
	default:
		return errors.New("流量重置周期无效")
	}
	if input.SpeedLimit < 0 || input.SpeedLimit > 100000 {
		return errors.New("出口速率须在 0 至 100000 Mbps 之间")
	}
	if input.SpeedLimitUp < 0 || input.SpeedLimitUp > 100000 || input.SpeedLimitDown < 0 || input.SpeedLimitDown > 100000 {
		return errors.New("上下行速率须在 0 至 100000 Mbps 之间")
	}
	input.SpeedLimitMode = strings.ToLower(strings.TrimSpace(input.SpeedLimitMode))
	if input.SpeedLimitMode == "" {
		input.SpeedLimitMode = "total"
	}
	if input.SpeedLimitMode != "total" && input.SpeedLimitMode != "per-conn" {
		return errors.New("限速模式仅支持 total 或 per-conn")
	}
	input.CustomerName = strings.TrimSpace(input.CustomerName)
	if utf8.RuneCountInString(input.CustomerName) > 80 {
		return errors.New("客户昵称不得超过 80 个字符")
	}
	input.CustomerNote = strings.TrimSpace(input.CustomerNote)
	if utf8.RuneCountInString(input.CustomerNote) > 500 {
		return errors.New("客户备注不得超过 500 个字符")
	}
	if len(input.Tags) > 10 {
		return errors.New("标签最多 10 个")
	}
	if len(input.Tags) > 0 {
		tags := make([]string, 0, len(input.Tags))
		seenTags := map[string]bool{}
		for _, raw := range input.Tags {
			tag := strings.TrimSpace(raw)
			if tag == "" {
				continue
			}
			if utf8.RuneCountInString(tag) > 24 {
				return errors.New("单个标签不得超过 24 个字符")
			}
			if !seenTags[tag] {
				seenTags[tag] = true
				tags = append(tags, tag)
			}
		}
		input.Tags = tags
	}
	input.Slug = strings.TrimSpace(input.Slug)
	if input.Slug != "" && !validSubscriptionSlug(input.Slug) {
		return errors.New("短别名须为 2 至 32 位小写字母、数字或连字符，且不能与 16 位 Token 格式冲突")
	}
	if input.Support != nil {
		if err := input.Support.validate(false); err != nil {
			return err
		}
	}
	if input.Portal != nil {
		if err := input.Portal.validate(); err != nil {
			return err
		}
	}
	if input.ExpiryTime < 0 {
		return errors.New("到期时间无效")
	}
	if len(input.Members) == 0 || len(input.Members) > 200 {
		return errors.New("请选择 1 至 200 个节点")
	}
	seen := map[subscriptionPlanMember]bool{}
	for _, member := range input.Members {
		if !fleet.SafeName(member.NodeID) || member.InboundID == "" || member.ClientID == "" ||
			strings.ContainsAny(member.InboundID+member.ClientID, "\x1f") || seen[member] {
			return errors.New("节点成员无效或重复")
		}
		seen[member] = true
	}
	return nil
}

func (a *App) subscriptionPlanCatalog(store subscriptionPlanStore) []subscriptionPlanNode {
	owners := map[subscriptionPlanMember]string{}
	for _, plan := range store.Plans {
		for _, member := range plan.Members {
			owners[member] = plan.ID
		}
	}
	catalog := []subscriptionPlanNode{}
	for _, node := range a.fleet.store.Nodes() {
		if node.Revoked || node.Desired == nil || node.EffectiveAddress() == "" {
			continue
		}
		var state State
		if json.Unmarshal(node.Desired.Model, &state) != nil {
			continue
		}
		clearSubscriptionPolicy(&state)
		for _, inbound := range state.Inbounds {
			if !supportsSubscriptionPlan(inbound) {
				continue
			}
			for _, client := range inbound.Clients {
				member := subscriptionPlanMember{node.ID, inbound.ID, client.ID}
				if subscriptionProxy(inbound, client, node.EffectiveAddress()) == nil {
					continue
				}
				catalog = append(catalog, subscriptionPlanNode{
					subscriptionPlanMember: member, NodeName: node.Name, Address: node.EffectiveAddress(),
					InboundName: inbound.Name, Type: inbound.Type, Port: inbound.Port, Username: subscriptionUsername(client),
					PlanID: owners[member], SpeedLimit: supportsPlanSpeedLimit(inbound),
				})
			}
		}
	}
	sort.Slice(catalog, func(i, j int) bool {
		left, right := catalog[i], catalog[j]
		if left.NodeName != right.NodeName {
			return left.NodeName < right.NodeName
		}
		if left.InboundName != right.InboundName {
			return left.InboundName < right.InboundName
		}
		return left.Username < right.Username
	})
	return catalog
}

func (plan subscriptionPlan) expired(now time.Time) bool {
	return plan.ExpiryTime > 0 && plan.ExpiryTime <= now.UnixMilli()
}

func (plan subscriptionPlan) suspended(now time.Time) bool {
	return !plan.Enabled || plan.expired(now) || plan.TrafficLimit > 0 &&
		plan.TrafficLimit <= plan.Uploaded+plan.Downloaded+plan.LegacyCombined
}

func subscriptionPlanBaseURL(settings Settings, r *http.Request) string {
	host := subscriptionPublicHost(settings, r)
	if settings.SubscriptionPort != 0 {
		if hostname, _, err := net.SplitHostPort(host); err == nil {
			host = hostname
		}
		host = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(settings.SubscriptionPort))
	}
	return subscriptionScheme(r) + "://" + host
}

func planURLs(settings Settings, r *http.Request, token string) (string, string) {
	page := subscriptionPlanBaseURL(settings, r) + subscriptionPlanPrefix + token
	return page, page + "/clash"
}

func subscriptionPlanPortalURLs(settings Settings, r *http.Request, defaults subscriptionPlanDefaults, plan subscriptionPlan) (string, string) {
	key := plan.Token
	if plan.Slug != "" {
		key = plan.Slug
	}
	prefix := normalizedSubscriptionPlanDefaults(defaults).PortalPrefix
	portal := subscriptionPlanBaseURL(settings, r) + prefix + key
	return portal, portal + "/clash"
}

func nextSubscriptionPlanReset(plan subscriptionPlan, now time.Time) int64 {
	last := plan.LastTrafficReset
	if last.IsZero() {
		last = now
	}
	last = last.In(now.Location())
	switch plan.ResetPeriod {
	case "hourly":
		next := last.Add(time.Hour)
		if !next.After(now) {
			steps := now.Sub(last)/time.Hour + 1
			next = last.Add(steps * time.Hour)
		}
		return next.UnixMilli()
	case "daily":
		return time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location()).UnixMilli()
	case "weekly":
		days := (8 - int(now.Weekday())) % 7
		if days == 0 {
			days = 7
		}
		return time.Date(now.Year(), now.Month(), now.Day()+days, 0, 0, 0, 0, now.Location()).UnixMilli()
	case "monthly":
		return time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, now.Location()).UnixMilli()
	default:
		return 0
	}
}

func subscriptionPortalBool(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}

func subscriptionPlanSpeedLimitText(up, down int, mode string) string {
	if up <= 0 && down <= 0 {
		return ""
	}
	if up > 0 && down > 0 && up == down {
		return fmt.Sprintf("%d Mbps", up)
	}
	modeText := "总限速"
	if strings.EqualFold(strings.TrimSpace(mode), "per-conn") {
		modeText = "单连接"
	}
	switch {
	case up > 0 && down > 0:
		return fmt.Sprintf("↑%d / ↓%d Mbps (%s)", up, down, modeText)
	case up > 0:
		return fmt.Sprintf("↑%d Mbps (%s)", up, modeText)
	default:
		return fmt.Sprintf("↓%d Mbps (%s)", down, modeText)
	}
}

func unreadSubscriptionPlanMessages(messages []subscriptionPlanMessage) int {
	count := 0
	for index := len(messages) - 1; index >= 0; index-- {
		if messages[index].Sender == "admin" {
			break
		}
		if messages[index].Sender == "customer" {
			count++
		}
	}
	return count
}

func (a *App) subscriptionPlanDefaultsSnapshot() subscriptionPlanDefaults {
	defaults := subscriptionPlanDefaults{PortalPrefix: subscriptionPortalPrefix}
	if a.fleet == nil {
		return defaults
	}
	a.fleet.mu.Lock()
	store, err := loadSubscriptionPlans(a.fleet.dataDir)
	a.fleet.mu.Unlock()
	if err != nil {
		return defaults
	}
	return normalizedSubscriptionPlanDefaults(store.Defaults)
}

func (a *App) subscriptionPlanView(plan subscriptionPlan, r *http.Request) subscriptionPlanView {
	return a.subscriptionPlanViewWithDefaults(plan, r, a.subscriptionPlanDefaultsSnapshot())
}

func (a *App) subscriptionPlanViewWithDefaults(plan subscriptionPlan, r *http.Request, defaults subscriptionPlanDefaults) subscriptionPlanView {
	now := a.subscriptionPlanTime()
	settings := a.manager.settingsSnapshot()
	page, clash := planURLs(settings, r, plan.Token)
	portalURL, portalClashURL := subscriptionPlanPortalURLs(settings, r, defaults, plan)
	if a.fleet != nil {
		plan.PullAudit = a.fleet.effectivePlanPullAudit(plan)
	}
	pending := map[string]bool{}
	for _, member := range plan.Members {
		if _, checked := pending[member.NodeID]; checked {
			continue
		}
		node := a.fleet.store.Node(member.NodeID)
		pending[member.NodeID] = node == nil || node.Revoked || node.Desired == nil ||
			node.Status.Revision != node.Desired.Revision || node.Status.Digest != node.Desired.Digest
	}
	count := 0
	for _, waiting := range pending {
		if waiting {
			count++
		}
	}
	dailyUsage := append([]subscriptionPlanDailyUsage(nil), plan.DailyUsage...)
	sort.Slice(dailyUsage, func(i, j int) bool { return dailyUsage[i].Date < dailyUsage[j].Date })
	messages := append([]subscriptionPlanMessage(nil), plan.Messages...)
	return subscriptionPlanView{
		subscriptionPlanInput: plan.subscriptionPlanInput,
		ID:                    plan.ID,
		CustomerName:          plan.CustomerName,
		Tags:                  append([]string(nil), plan.Tags...),
		Slug:                  plan.Slug,
		PortalURL:             portalURL,
		PortalClashURL:        portalClashURL,
		PageURL:               page,
		ClashURL:              clash,
		SpeedLimitUp:          plan.effectiveUpMbps(),
		SpeedLimitDown:        plan.effectiveDownMbps(),
		SpeedLimitMode:        plan.effectiveSpeedLimitMode(),
		NextResetAt:           nextSubscriptionPlanReset(plan, now),
		DailyUsage:            dailyUsage,
		PullCount:             plan.PullAudit.PullCount,
		LastPullAt:            plan.PullAudit.LastPullAt,
		UnreadMessages:        unreadSubscriptionPlanMessages(messages),
		Messages:              messages,
		Support:               effectiveSubscriptionPlanSupport(plan, defaults.Support),
		Portal:                effectiveSubscriptionPlanPortal(plan, defaults.Portal),
		SupportOverride:       plan.Support,
		PortalOverride:        plan.Portal,
		Uploaded:              plan.Uploaded,
		Downloaded:            plan.Downloaded,
		LegacyCombined:        plan.LegacyCombined,
		Suspended:             plan.suspended(now),
		Expired:               plan.expired(now),
		PendingNodes:          count,
	}
}

func (a *App) subscriptionPlanTime() time.Time {
	now := time.Now()
	if location, err := resolveTimeLocation(a.manager.settingsSnapshot().TimeLocation); err == nil {
		return now.In(location)
	}
	return now
}

func (a *App) handleSubscriptionPlans(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		a.handleSubscriptionPlan(w, r, "", "")
		return
	}
	f := a.fleet
	f.mu.Lock()
	store, err := f.reconcileSubscriptionPlans(a.subscriptionPlanTime())
	f.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
		return
	}
	views := make([]subscriptionPlanView, 0, len(store.Plans))
	for _, plan := range store.Plans {
		views = append(views, a.subscriptionPlanViewWithDefaults(plan, r, store.Defaults))
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: map[string]any{"plans": views, "nodes": a.subscriptionPlanCatalog(store)}})
}

func (a *App) handleSubscriptionPlan(w http.ResponseWriter, r *http.Request, id, action string) {
	var input *subscriptionPlanInput
	var replyContent string
	switch {
	case action == "" && (id == "" && r.Method == http.MethodPost || id != "" && r.Method == http.MethodPut):
		input = new(subscriptionPlanInput)
		if err := decodeJSON(r, input); err != nil {
			writeJSON(w, http.StatusBadRequest, apiResponse{Message: a.tr("请求无效")})
			return
		}
	case id != "" && action == "reply" && r.Method == http.MethodPost:
		var body struct {
			Content string `json:"content"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, apiResponse{Message: a.tr("请求无效")})
			return
		}
		replyContent = body.Content
	case id != "" && r.Method == http.MethodPost &&
		(action == "reset" || action == "rotate-token" || action == "messages/clear"):
	case id != "" && action == "audit" && r.Method == http.MethodGet:
		a.handleSubscriptionPlanAudit(w, r, id)
		return
	case id != "" && action == "" && r.Method == http.MethodDelete:
	default:
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	var plan subscriptionPlan
	var err error
	switch action {
	case "rotate-token":
		plan, err = a.rotateSubscriptionPlanToken(id)
	case "reply":
		plan, err = a.appendAdminSubscriptionPlanMessage(id, replyContent)
	case "messages/clear":
		plan, err = a.clearSubscriptionPlanMessages(id)
	default:
		plan, err = a.updateSubscriptionPlan(id, action, input)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiResponse{Message: a.tr(err.Error())})
		return
	}
	if plan.ID == "" {
		writeJSON(w, http.StatusOK, apiResponse{OK: true})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: a.subscriptionPlanView(plan, r)})
}

func (a *App) updateSubscriptionPlan(id, action string, input *subscriptionPlanInput) (subscriptionPlan, error) {
	f := a.fleet
	f.mu.Lock()
	defer f.mu.Unlock()
	store, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		return subscriptionPlan{}, err
	}
	index := slices.IndexFunc(store.Plans, func(plan subscriptionPlan) bool { return plan.ID == id })
	if id != "" && index < 0 {
		return subscriptionPlan{}, errors.New("订阅方案不存在")
	}
	if input != nil {
		if err := input.validate(); err != nil {
			return subscriptionPlan{}, err
		}
		if input.Slug != "" {
			for otherIndex, other := range store.Plans {
				if otherIndex == index {
					continue
				}
				if other.Slug == input.Slug || other.Token == input.Slug {
					return subscriptionPlan{}, errors.New("短别名已被其他订阅方案占用")
				}
			}
		}
		catalog := map[subscriptionPlanMember]subscriptionPlanNode{}
		for _, node := range a.subscriptionPlanCatalog(store) {
			catalog[node.subscriptionPlanMember] = node
		}
		for _, member := range input.Members {
			node, found := catalog[member]
			if !found {
				return subscriptionPlan{}, errors.New("所选节点已移除、已吊销或无法生成 Clash 订阅")
			}
			if node.PlanID != "" && node.PlanID != id {
				return subscriptionPlan{}, errors.New("所选节点已属于其他订阅方案")
			}
			if input.hasRateLimit() && !node.SpeedLimit {
				return subscriptionPlan{}, errors.New("多用户共享入站请先使用一键独立端口隔离后再限速")
			}
		}
	}
	now := a.subscriptionPlanTime()
	nodes := newPlanNodeLookup(f.store)
	accountPlans(&store, nodes, now)
	var plan subscriptionPlan
	switch {
	case id == "":
		token, err := newSubscriptionPlanToken(store, -1, input.Slug)
		if err != nil {
			return plan, err
		}
		plan = subscriptionPlan{subscriptionPlanInput: *input, ID: fleet.ID(), Token: token, LastTrafficReset: now}
		plan.account(nodes, now)
		store.Plans = append(store.Plans, plan)
	case input != nil:
		plan = store.Plans[index]
		plan.subscriptionPlanInput = *input
		plan.account(nodes, now)
		store.Plans[index] = plan
	case action == "reset":
		plan = store.Plans[index]
		plan.reset(now)
		store.Plans[index] = plan
	default:
		store.Plans = slices.Delete(store.Plans, index, index+1)
	}
	store.rememberPolicyNodes()
	if err := f.saveSubscriptionPlans(store); err != nil {
		return subscriptionPlan{}, err
	}
	if err := f.syncSubscriptionPolicies(store, nodes, now); err != nil {
		log.Printf("subscription plan policy: %v", err)
	}
	return plan, nil
}

func planKeyInUse(store subscriptionPlanStore, key string, excludeIndex int, extra ...string) bool {
	if key == "" {
		return false
	}
	for _, reserved := range extra {
		if reserved != "" && reserved == key {
			return true
		}
	}
	for index, plan := range store.Plans {
		if index == excludeIndex {
			continue
		}
		if plan.Token == key || plan.Slug == key {
			return true
		}
	}
	return false
}

func newSubscriptionPlanToken(store subscriptionPlanStore, excludeIndex int, extra ...string) (string, error) {
	for attempt := 0; attempt < 256; attempt++ {
		token, err := randomSubscriptionToken()
		if err != nil {
			return "", err
		}
		if !planKeyInUse(store, token, excludeIndex, extra...) {
			return token, nil
		}
	}
	return "", errors.New("无法生成唯一订阅 Token")
}

func (a *App) rotateSubscriptionPlanToken(id string) (subscriptionPlan, error) {
	f := a.fleet
	f.mu.Lock()
	defer f.mu.Unlock()
	store, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		return subscriptionPlan{}, err
	}
	index := slices.IndexFunc(store.Plans, func(plan subscriptionPlan) bool { return plan.ID == id })
	if index < 0 {
		return subscriptionPlan{}, errors.New("订阅方案不存在")
	}
	plan := store.Plans[index]
	token, err := newSubscriptionPlanToken(store, index, plan.Token, plan.Slug)
	if err != nil {
		return subscriptionPlan{}, err
	}
	plan.Token = token
	store.Plans[index] = plan
	if err = f.saveSubscriptionPlans(store); err != nil {
		return subscriptionPlan{}, err
	}
	return plan, nil
}

func normalizeSubscriptionPlanMessageContent(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", errors.New("留言内容编码无效")
	}
	content := strings.TrimSpace(raw)
	if content == "" {
		return "", errors.New("留言内容不能为空")
	}
	if utf8.RuneCountInString(content) > 500 {
		return "", errors.New("留言内容不得超过 500 个字符")
	}
	if strings.ContainsAny(content, "<>") {
		return "", errors.New("留言内容仅支持纯文本")
	}
	for _, character := range content {
		if character == '\n' || character == '\r' || character == '\t' {
			continue
		}
		if unicode.IsControl(character) {
			return "", errors.New("留言内容包含无效控制字符")
		}
	}
	return content, nil
}

func appendSubscriptionPlanMessage(messages []subscriptionPlanMessage, message subscriptionPlanMessage) []subscriptionPlanMessage {
	messages = append(messages, message)
	if len(messages) > subscriptionPlanMaxMessages {
		messages = append([]subscriptionPlanMessage(nil), messages[len(messages)-subscriptionPlanMaxMessages:]...)
	}
	return messages
}

func (a *App) appendAdminSubscriptionPlanMessage(id, raw string) (subscriptionPlan, error) {
	content, err := normalizeSubscriptionPlanMessageContent(raw)
	if err != nil {
		return subscriptionPlan{}, err
	}
	f := a.fleet
	f.mu.Lock()
	defer f.mu.Unlock()
	store, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		return subscriptionPlan{}, err
	}
	index := slices.IndexFunc(store.Plans, func(plan subscriptionPlan) bool { return plan.ID == id })
	if index < 0 {
		return subscriptionPlan{}, errors.New("订阅方案不存在")
	}
	plan := store.Plans[index]
	now := a.subscriptionPlanTime()
	message := subscriptionPlanMessage{
		ID:        fleet.ID(),
		Sender:    "admin",
		Content:   content,
		CreatedAt: now.Format(time.RFC3339),
	}
	plan.Messages = appendSubscriptionPlanMessage(plan.Messages, message)
	store.Plans[index] = plan
	if err = f.saveSubscriptionPlans(store); err != nil {
		return subscriptionPlan{}, err
	}
	return plan, nil
}

func (a *App) clearSubscriptionPlanMessages(id string) (subscriptionPlan, error) {
	f := a.fleet
	f.mu.Lock()
	defer f.mu.Unlock()
	store, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		return subscriptionPlan{}, err
	}
	index := slices.IndexFunc(store.Plans, func(plan subscriptionPlan) bool { return plan.ID == id })
	if index < 0 {
		return subscriptionPlan{}, errors.New("订阅方案不存在")
	}
	plan := store.Plans[index]
	plan.Messages = nil
	store.Plans[index] = plan
	if err = f.saveSubscriptionPlans(store); err != nil {
		return subscriptionPlan{}, err
	}
	return plan, nil
}

func (a *App) handleSubscriptionPlanAudit(w http.ResponseWriter, r *http.Request, id string) {
	f := a.fleet
	if f == nil {
		http.NotFound(w, r)
		return
	}
	f.mu.Lock()
	store, err := loadSubscriptionPlans(f.dataDir)
	f.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
		return
	}
	index := slices.IndexFunc(store.Plans, func(plan subscriptionPlan) bool { return plan.ID == id })
	if index < 0 {
		writeJSON(w, http.StatusNotFound, apiResponse{Message: a.tr("订阅方案不存在")})
		return
	}
	plan := store.Plans[index]
	audit := f.effectivePlanPullAudit(plan)
	messages := append([]subscriptionPlanMessage(nil), plan.Messages...)
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: map[string]any{
		"pullAudit":      audit,
		"messages":       messages,
		"unreadMessages": unreadSubscriptionPlanMessages(messages),
	}})
}

func (a *App) handleSubscriptionPlanSettings(w http.ResponseWriter, r *http.Request) {
	f := a.fleet
	if f == nil {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		f.mu.Lock()
		store, err := loadSubscriptionPlans(f.dataDir)
		f.mu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: normalizedSubscriptionPlanDefaults(store.Defaults)})
	case http.MethodPut:
		var defaults subscriptionPlanDefaults
		if err := decodeJSON(r, &defaults); err != nil {
			writeJSON(w, http.StatusBadRequest, apiResponse{Message: a.tr("请求无效")})
			return
		}
		if err := defaults.validate(); err != nil {
			writeJSON(w, http.StatusBadRequest, apiResponse{Message: a.tr(err.Error())})
			return
		}
		f.mu.Lock()
		store, err := loadSubscriptionPlans(f.dataDir)
		if err == nil {
			store.Defaults = defaults
			err = f.saveSubscriptionPlans(store)
		}
		f.mu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusBadRequest, apiResponse{Message: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: defaults})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
	}
}

type subscriptionPlanIsolateInput struct {
	NodeID    string `json:"nodeId"`
	InboundID string `json:"inboundId"`
	ClientID  string `json:"clientId"`
	Port      int    `json:"port,omitempty"`
}

type subscriptionPlanIsolatedMember struct {
	NodeID    string `json:"nodeId"`
	InboundID string `json:"inboundId"`
	ClientID  string `json:"clientId"`
}

func cloneSubscriptionPlanStore(store subscriptionPlanStore) subscriptionPlanStore {
	data, _ := json.Marshal(store)
	var clone subscriptionPlanStore
	_ = json.Unmarshal(data, &clone)
	return clone
}

func truncatedRunes(value string, maxLength int) string {
	runes := []rune(value)
	if len(runes) <= maxLength {
		return value
	}
	return string(runes[:maxLength])
}

func uniqueIsolatedInboundName(inbounds []Inbound, original, clientName string) string {
	base := strings.TrimSpace(original)
	if base == "" {
		base = "inbound"
	}
	suffix := " isolated"
	if client := strings.TrimSpace(clientName); client != "" {
		suffix = " - " + truncatedRunes(client, 32)
	}
	base = truncatedRunes(base, max(1, 80-utf8.RuneCountInString(suffix)))
	base += suffix
	used := map[string]bool{}
	for _, inbound := range inbounds {
		used[inbound.Name] = true
	}
	if !used[base] {
		return base
	}
	for index := 2; ; index++ {
		candidate := fmt.Sprintf("%s %d", base, index)
		if !used[candidate] {
			return candidate
		}
	}
}

func newIsolatedInboundID(inbounds []Inbound) (string, error) {
	for attempt := 0; attempt < 64; attempt++ {
		var token string
		if err := randomToken(&token); err != nil {
			return "", err
		}
		id := token[:12]
		unique := true
		for _, inbound := range inbounds {
			if inbound.ID == id {
				unique = false
				break
			}
		}
		if unique {
			return id, nil
		}
	}
	return "", errors.New("无法生成唯一入站 ID")
}

func newIsolatedClientID(previous string) (string, error) {
	for attempt := 0; attempt < 64; attempt++ {
		var token string
		if err := randomToken(&token); err != nil {
			return "", err
		}
		id := token[:12]
		if id != previous {
			return id, nil
		}
	}
	return "", errors.New("无法生成新客户端 ID")
}

func isolatedInboundPortConflict(state State, source Inbound, port int, checkBind bool) error {
	if port < 1 || port > 65535 {
		return errors.New("端口必须在 1 至 65535 之间")
	}
	if conflict := reservedPanelPortConflict(state.Settings, source.Listen, port); conflict != "" {
		return fmt.Errorf("端口 %d 已被%s占用", port, conflict)
	}
	for _, existing := range state.Inbounds {
		if existing.Port == port && listenAddressesOverlap(existing.Listen, source.Listen) {
			return fmt.Errorf("端口 %d 已被入口 %q 使用", port, existing.Name)
		}
	}
	if checkBind {
		tcp, udp := inboundBindNetworks(source)
		listen, _ := parseInboundListen(source.Listen)
		address := net.JoinHostPort(listen, strconv.Itoa(port))
		if tcp && inboundAddressInUse(probeInboundPort("tcp", address)) ||
			udp && inboundAddressInUse(probeInboundPort("udp", address)) {
			return fmt.Errorf("入站监听地址已被占用: %s", address)
		}
	}
	return nil
}

func (f *fleetConsole) isolateSubscriptionPlanMember(input subscriptionPlanIsolateInput) (subscriptionPlanIsolatedMember, error) {
	if !fleet.SafeName(input.NodeID) || input.InboundID == "" || input.ClientID == "" {
		return subscriptionPlanIsolatedMember{}, errors.New("节点成员参数无效")
	}
	if input.Port < 0 || input.Port > 65535 {
		return subscriptionPlanIsolatedMember{}, errors.New("端口必须在 1 至 65535 之间")
	}
	node := f.store.Node(input.NodeID)
	if node == nil || node.Revoked || node.Desired == nil {
		return subscriptionPlanIsolatedMember{}, errors.New("节点不存在、已吊销或尚未发布配置")
	}
	editor, err := f.editor(input.NodeID)
	if err != nil {
		return subscriptionPlanIsolatedMember{}, err
	}
	port := input.Port
	if port == 0 {
		port, err = editor.manager.availableInboundPort()
		if err != nil {
			return subscriptionPlanIsolatedMember{}, err
		}
	}
	m := editor.manager
	m.mu.Lock()
	before := copyState(m.state)
	sourceIndex := slices.IndexFunc(m.state.Inbounds, func(inbound Inbound) bool { return inbound.ID == input.InboundID })
	if sourceIndex < 0 {
		m.mu.Unlock()
		return subscriptionPlanIsolatedMember{}, errors.New("入站不存在")
	}
	source := m.state.Inbounds[sourceIndex]
	if source.Native != nil || !supportsSubscriptionPlan(source) {
		m.mu.Unlock()
		return subscriptionPlanIsolatedMember{}, errors.New("该入站不支持订阅方案隔离")
	}
	if len(source.Clients) < 2 {
		m.mu.Unlock()
		return subscriptionPlanIsolatedMember{}, errors.New("该入站已是单用户，无需隔离")
	}
	clientIndex := slices.IndexFunc(source.Clients, func(client Client) bool { return client.ID == input.ClientID })
	if clientIndex < 0 {
		m.mu.Unlock()
		return subscriptionPlanIsolatedMember{}, errors.New("客户端不存在")
	}
	if err = isolatedInboundPortConflict(m.state, source, port, !m.remote); err != nil {
		m.mu.Unlock()
		return subscriptionPlanIsolatedMember{}, err
	}
	inboundID, err := newIsolatedInboundID(m.state.Inbounds)
	if err != nil {
		m.mu.Unlock()
		return subscriptionPlanIsolatedMember{}, err
	}
	selected := source.Clients[clientIndex]
	clientID, err := newIsolatedClientID(selected.ID)
	if err != nil {
		m.mu.Unlock()
		return subscriptionPlanIsolatedMember{}, err
	}
	cloned := source
	cloned.SyncOrigin = nil
	cloned.LegacySeed = nil
	cloned.ID = inboundID
	cloned.Name = uniqueIsolatedInboundName(m.state.Inbounds, source.Name, selected.Name)
	cloned.Port = port
	cloned.Traffic = TrafficStats{}
	cloned.LastTrafficReset = ""
	cloned.CreatedAt = time.Now().Format(time.RFC3339)
	selected.ID = clientID
	cloned.Clients = []Client{selected}
	cloned, err = normalizeInboundForSave(cloned)
	if err != nil {
		m.mu.Unlock()
		return subscriptionPlanIsolatedMember{}, err
	}
	remaining := make([]Client, 0, len(source.Clients)-1)
	for index, client := range source.Clients {
		if index != clientIndex {
			remaining = append(remaining, client)
		}
	}
	m.state.Inbounds[sourceIndex].Clients = remaining
	m.state.Inbounds = append(m.state.Inbounds, cloned)
	if err = m.saveLocked(); err != nil {
		m.state = before
		m.mu.Unlock()
		return subscriptionPlanIsolatedMember{}, err
	}
	m.mu.Unlock()

	oldMember := subscriptionPlanMember{NodeID: input.NodeID, InboundID: input.InboundID, ClientID: input.ClientID}
	newMember := subscriptionPlanMember{NodeID: input.NodeID, InboundID: cloned.ID, ClientID: clientID}
	originalPlans, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		m.mu.Lock()
		m.state = before
		_ = m.saveLocked()
		m.mu.Unlock()
		return subscriptionPlanIsolatedMember{}, err
	}
	plans := cloneSubscriptionPlanStore(originalPlans)
	plansChanged := false
	for planIndex := range plans.Plans {
		for memberIndex := range plans.Plans[planIndex].Members {
			if plans.Plans[planIndex].Members[memberIndex] == oldMember {
				plans.Plans[planIndex].Members[memberIndex] = newMember
				plansChanged = true
			}
		}
	}
	if plansChanged {
		plans.rememberPolicyNodes()
		if err = f.saveSubscriptionPlans(plans); err != nil {
			m.mu.Lock()
			m.state = before
			_ = m.saveLocked()
			m.mu.Unlock()
			return subscriptionPlanIsolatedMember{}, err
		}
	}
	if _, err = f.publish(input.NodeID, editor, nil); err != nil {
		if plansChanged {
			_ = f.saveSubscriptionPlans(originalPlans)
		}
		m.mu.Lock()
		m.state = before
		_ = m.saveLocked()
		m.mu.Unlock()
		return subscriptionPlanIsolatedMember{}, err
	}
	return subscriptionPlanIsolatedMember{NodeID: newMember.NodeID, InboundID: newMember.InboundID, ClientID: newMember.ClientID}, nil
}

func (a *App) handleSubscriptionPlanIsolateMember(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	var input subscriptionPlanIsolateInput
	if err := decodeJSON(r, &input); err != nil {
		writeJSON(w, http.StatusBadRequest, apiResponse{Message: a.tr("请求无效")})
		return
	}
	f := a.fleet
	if f == nil {
		http.NotFound(w, r)
		return
	}
	f.mu.Lock()
	result, err := f.isolateSubscriptionPlanMember(input)
	f.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiResponse{Message: a.tr(err.Error())})
		return
	}
	if err = a.refreshFleetSubscriptions(); err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: result})
}

func newPlanNodeLookup(store *control.Store) func(string) *control.Node {
	cache := map[string]*control.Node{}
	return func(id string) *control.Node {
		node, ok := cache[id]
		if !ok {
			node = store.Node(id)
			cache[id] = node
		}
		return node
	}
}

func (plan *subscriptionPlan) reset(now time.Time) {
	plan.Uploaded, plan.Downloaded, plan.LegacyCombined = 0, 0, 0
	plan.LastTrafficReset = now
	// Keep samples from offline nodes until they report again, at which point
	// the ordinary delta accounts for their traffic since the last report.
}

func trafficDelta(current, previous uint64) uint64 {
	if current < previous {
		return current // agent's lifetime counter restarted
	}
	return current - previous
}

func (plan *subscriptionPlan) account(nodes func(string) *control.Node, now time.Time) bool {
	reset := !plan.LastTrafficReset.IsZero() && trafficResetDue(plan.ResetPeriod, 1, plan.LastTrafficReset.In(now.Location()), now)
	if reset {
		plan.reset(now)
	}
	if plan.Samples == nil {
		plan.Samples = map[string]subscriptionPlanCounters{}
	}
	changed := reset
	members := map[string]bool{}
	for _, member := range plan.Members {
		key := member.key()
		members[key] = true
		node := nodes(member.NodeID)
		if node == nil || node.Revoked {
			continue
		}
		usage, ok := node.Status.Traffic[member.usageKey()]
		if !ok {
			continue
		}
		current := subscriptionPlanCounters{
			Up: max(usage.Up, usage.AllTimeUp), Down: max(usage.Down, usage.AllTimeDown),
			Legacy: max(usage.LegacyCombined, usage.AllTimeLegacyCombined),
		}
		previous, seen := plan.Samples[key]
		if seen && !reset {
			upDelta := trafficDelta(current.Up, previous.Up)
			downDelta := trafficDelta(current.Down, previous.Down)
			plan.Uploaded += upDelta
			plan.Downloaded += downDelta
			plan.LegacyCombined += trafficDelta(current.Legacy, previous.Legacy)
			if plan.recordDailyUsage(now, upDelta, downDelta) {
				changed = true
			}
		}
		if !seen || current != previous {
			plan.Samples[key] = current
			changed = true
		}
	}
	for key := range plan.Samples {
		if !members[key] {
			delete(plan.Samples, key)
			changed = true
		}
	}
	if plan.pruneDailyUsage(now) {
		changed = true
	}
	return changed
}

func (plan *subscriptionPlan) recordDailyUsage(now time.Time, up, down uint64) bool {
	if up == 0 && down == 0 {
		return false
	}
	date := now.Format("2006-01-02")
	for index := range plan.DailyUsage {
		if plan.DailyUsage[index].Date == date {
			plan.DailyUsage[index].Up += up
			plan.DailyUsage[index].Down += down
			return true
		}
	}
	plan.DailyUsage = append(plan.DailyUsage, subscriptionPlanDailyUsage{Date: date, Up: up, Down: down})
	sort.Slice(plan.DailyUsage, func(i, j int) bool { return plan.DailyUsage[i].Date < plan.DailyUsage[j].Date })
	return true
}

func (plan *subscriptionPlan) pruneDailyUsage(now time.Time) bool {
	if len(plan.DailyUsage) == 0 {
		return false
	}
	cutoff := now.AddDate(0, 0, -(subscriptionPlanMaxDailyUsageDays - 1)).Format("2006-01-02")
	kept := make([]subscriptionPlanDailyUsage, 0, len(plan.DailyUsage))
	changed := false
	for _, entry := range plan.DailyUsage {
		if entry.Date < cutoff {
			changed = true
			continue
		}
		kept = append(kept, entry)
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].Date < kept[j].Date })
	if len(kept) != len(plan.DailyUsage) {
		changed = true
	}
	if changed {
		plan.DailyUsage = kept
	}
	return changed
}

func accountPlans(store *subscriptionPlanStore, nodes func(string) *control.Node, now time.Time) bool {
	changed := false
	for index := range store.Plans {
		changed = store.Plans[index].account(nodes, now) || changed
	}
	return changed
}

type subscriptionPlanPullPending struct {
	Count      uint64
	LastPullAt string
	LastIP     string
	LastUA     string
	Events     []subscriptionPlanPullEvent
	NextSeq    uint64
	Flushing   bool
	LastFlush  time.Time
}

type subscriptionPlanPullFlush struct {
	Count      uint64
	LastPullAt string
	LastIP     string
	LastUA     string
	Events     []subscriptionPlanPullEvent
	MaxSeq     uint64
}

func truncateSubscriptionPlanAuditText(value string, limit int) string {
	if !utf8.ValidString(value) {
		value = strings.ToValidUTF8(value, "")
	}
	value = strings.Map(func(character rune) rune {
		if unicode.IsControl(character) {
			return ' '
		}
		return character
	}, value)
	value = strings.TrimSpace(value)
	runes := []rune(value)
	if len(runes) > limit {
		value = string(runes[:limit])
	}
	return value
}

func subscriptionPlanPullIP(r *http.Request) string {
	address := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(address); err == nil {
		address = host
	}
	address = strings.Trim(address, "[]")
	return truncateSubscriptionPlanAuditText(address, 128)
}

func snapshotSubscriptionPlanPull(pending *subscriptionPlanPullPending) subscriptionPlanPullFlush {
	batch := subscriptionPlanPullFlush{
		Count:      pending.Count,
		LastPullAt: pending.LastPullAt,
		LastIP:     pending.LastIP,
		LastUA:     pending.LastUA,
		MaxSeq:     pending.NextSeq,
	}
	start := 0
	if len(pending.Events) > 20 {
		start = len(pending.Events) - 20
	}
	batch.Events = append([]subscriptionPlanPullEvent(nil), pending.Events[start:]...)
	return batch
}

func (f *fleetConsole) flushSubscriptionPlanPulls(batches map[string]subscriptionPlanPullFlush) error {
	if len(batches) == 0 {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	store, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		return err
	}
	changed := false
	for id, batch := range batches {
		index := slices.IndexFunc(store.Plans, func(plan subscriptionPlan) bool { return plan.ID == id })
		if index < 0 {
			continue
		}
		audit := &store.Plans[index].PullAudit
		audit.PullCount += batch.Count
		if batch.LastPullAt != "" {
			audit.LastPullAt = batch.LastPullAt
		}
		audit.LastIP = batch.LastIP
		audit.LastUA = batch.LastUA
		for _, event := range batch.Events {
			event.seq = 0
			audit.Recent = append(audit.Recent, event)
		}
		if len(audit.Recent) > 20 {
			audit.Recent = append([]subscriptionPlanPullEvent(nil), audit.Recent[len(audit.Recent)-20:]...)
		}
		changed = true
	}
	if !changed {
		return nil
	}
	return f.saveSubscriptionPlans(store)
}

func (f *fleetConsole) completeSubscriptionPlanPullFlush(batches map[string]subscriptionPlanPullFlush, flushErr error) {
	f.pullMu.Lock()
	defer f.pullMu.Unlock()
	for id, batch := range batches {
		pending := f.pullPending[id]
		if pending == nil {
			continue
		}
		pending.Flushing = false
		if flushErr != nil {
			continue
		}
		if pending.Count >= batch.Count {
			pending.Count -= batch.Count
		} else {
			pending.Count = 0
		}
		kept := make([]subscriptionPlanPullEvent, 0, len(pending.Events))
		for _, event := range pending.Events {
			if event.seq > batch.MaxSeq {
				kept = append(kept, event)
			}
		}
		pending.Events = kept
		if pending.Count == 0 && len(pending.Events) == 0 {
			delete(f.pullPending, id)
		}
	}
}

func (a *App) recordSubscriptionPlanPull(planID string, r *http.Request, route string) {
	f := a.fleet
	if f == nil || planID == "" {
		return
	}
	now := time.Now()
	event := subscriptionPlanPullEvent{
		At:   now.Format(time.RFC3339),
		IP:   subscriptionPlanPullIP(r),
		UA:   truncateSubscriptionPlanAuditText(r.UserAgent(), 256),
		Path: route,
	}
	f.pullMu.Lock()
	if f.pullPending == nil {
		f.pullPending = map[string]*subscriptionPlanPullPending{}
	}
	pending := f.pullPending[planID]
	if pending == nil {
		pending = &subscriptionPlanPullPending{}
		f.pullPending[planID] = pending
	}
	pending.Count++
	pending.LastPullAt = event.At
	pending.LastIP = event.IP
	pending.LastUA = event.UA
	pending.NextSeq++
	event.seq = pending.NextSeq
	pending.Events = append(pending.Events, event)
	if len(pending.Events) > 40 {
		pending.Events = append([]subscriptionPlanPullEvent(nil), pending.Events[len(pending.Events)-40:]...)
	}
	if pending.Flushing || !pending.LastFlush.IsZero() && now.Sub(pending.LastFlush) < subscriptionPullAuditInterval {
		f.pullMu.Unlock()
		return
	}
	pending.Flushing = true
	pending.LastFlush = now
	batch := snapshotSubscriptionPlanPull(pending)
	f.pullMu.Unlock()

	batches := map[string]subscriptionPlanPullFlush{planID: batch}
	err := f.flushSubscriptionPlanPulls(batches)
	f.completeSubscriptionPlanPullFlush(batches, err)
	if err != nil {
		log.Printf("subscription plan pull audit: %v", err)
	}
}

func (f *fleetConsole) flushPendingSubscriptionPlanPulls() {
	if f == nil {
		return
	}
	now := time.Now()
	batches := map[string]subscriptionPlanPullFlush{}
	f.pullMu.Lock()
	for id, pending := range f.pullPending {
		if pending == nil || pending.Count == 0 || pending.Flushing {
			continue
		}
		pending.Flushing = true
		pending.LastFlush = now
		batches[id] = snapshotSubscriptionPlanPull(pending)
	}
	f.pullMu.Unlock()
	if len(batches) == 0 {
		return
	}
	err := f.flushSubscriptionPlanPulls(batches)
	f.completeSubscriptionPlanPullFlush(batches, err)
	if err != nil {
		log.Printf("subscription plan pull audit: %v", err)
	}
}

func (f *fleetConsole) effectivePlanPullAudit(plan subscriptionPlan) subscriptionPlanPullAudit {
	audit := plan.PullAudit
	audit.Recent = append([]subscriptionPlanPullEvent(nil), plan.PullAudit.Recent...)
	if f == nil {
		return audit
	}
	f.pullMu.Lock()
	defer f.pullMu.Unlock()
	pending := f.pullPending[plan.ID]
	if pending == nil {
		return audit
	}
	audit.PullCount += pending.Count
	if pending.LastPullAt != "" {
		audit.LastPullAt = pending.LastPullAt
	}
	audit.LastIP = pending.LastIP
	audit.LastUA = pending.LastUA
	for _, event := range pending.Events {
		event.seq = 0
		audit.Recent = append(audit.Recent, event)
	}
	if len(audit.Recent) > 20 {
		audit.Recent = append([]subscriptionPlanPullEvent(nil), audit.Recent[len(audit.Recent)-20:]...)
	}
	return audit
}

func (f *fleetConsole) reconcileSubscriptionPlans(now time.Time) (subscriptionPlanStore, error) {
	store, err := loadSubscriptionPlans(f.dataDir)
	if err != nil || len(store.Plans) == 0 && len(store.PolicyNodes) == 0 {
		return store, err
	}
	nodes := newPlanNodeLookup(f.store)
	if accountPlans(&store, nodes, now) {
		if err := f.saveSubscriptionPlans(store); err != nil {
			return store, err
		}
	}
	if err := f.syncSubscriptionPolicies(store, nodes, now); err != nil {
		log.Printf("subscription plan policy: %v", err)
	}
	return store, nil
}

func (a *App) superviseSubscriptionPlans(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		a.fleet.mu.Lock()
		_, err := a.fleet.reconcileSubscriptionPlans(a.subscriptionPlanTime())
		a.fleet.mu.Unlock()
		if err != nil {
			log.Printf("subscription plan accounting: %v", err)
		}
		a.fleet.flushPendingSubscriptionPlanPulls()
	}
}

func parseSubscriptionPlanPublicRequest(r *http.Request) (key, suffix string, portal, ok bool) {
	path := r.URL.Path
	var prefix string
	switch {
	case strings.HasPrefix(path, subscriptionPortalPrefix):
		prefix = subscriptionPortalPrefix
		portal = true
	case strings.HasPrefix(path, subscriptionPlanPrefix):
		prefix = subscriptionPlanPrefix
	default:
		return "", "", false, false
	}
	key, suffix, _ = strings.Cut(strings.TrimPrefix(path, prefix), "/")
	if strings.Contains(suffix, "/") && !strings.HasPrefix(suffix, "payment/") {
		return "", "", false, false
	}
	if !validSubscriptionToken(key) && !validSubscriptionSlug(key) {
		return "", "", false, false
	}
	return key, suffix, portal, true
}

func (f *fleetConsole) subscriptionMessageRateLimitedLocked(planID string, now time.Time) bool {
	if f.messageRates == nil {
		f.messageRates = map[string][]time.Time{}
	}
	cutoff := now.Add(-subscriptionMessageRateWindow)
	timestamps := f.messageRates[planID]
	kept := timestamps[:0]
	for _, timestamp := range timestamps {
		if timestamp.After(cutoff) {
			kept = append(kept, timestamp)
		}
	}
	f.messageRates[planID] = kept
	return len(kept) >= subscriptionMessageRateLimit
}

func (f *fleetConsole) recordSubscriptionMessageLocked(planID string, now time.Time) {
	f.messageRates[planID] = append(f.messageRates[planID], now)
}

func (a *App) handleSubscriptionPlanMessage(w http.ResponseWriter, r *http.Request, key string) {
	var body struct {
		Content string `json:"content"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, apiResponse{Message: a.tr("请求无效")})
		return
	}
	content, err := normalizeSubscriptionPlanMessageContent(body.Content)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiResponse{Message: a.tr(err.Error())})
		return
	}
	f := a.fleet
	f.messageMu.Lock()
	defer f.messageMu.Unlock()
	f.mu.Lock()
	store, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		f.mu.Unlock()
		http.Error(w, "subscription unavailable", http.StatusServiceUnavailable)
		return
	}
	index := slices.IndexFunc(store.Plans, func(plan subscriptionPlan) bool {
		return plan.Token == key || plan.Slug != "" && plan.Slug == key
	})
	if index < 0 {
		f.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	plan := store.Plans[index]
	support := effectiveSubscriptionPlanSupport(plan, store.Defaults.Support)
	if support.Mode == "disabled" || !support.AllowMessages {
		f.mu.Unlock()
		writeJSON(w, http.StatusForbidden, apiResponse{Message: "customer messages are disabled"})
		return
	}
	now := a.subscriptionPlanTime()
	if f.subscriptionMessageRateLimitedLocked(plan.ID, now) {
		f.mu.Unlock()
		w.Header().Set("Retry-After", strconv.Itoa(int(subscriptionMessageRateWindow.Seconds())))
		writeJSON(w, http.StatusTooManyRequests, apiResponse{Message: "too many messages; try again later"})
		return
	}
	message := subscriptionPlanMessage{
		ID:        fleet.ID(),
		Sender:    "customer",
		Content:   content,
		CreatedAt: now.Format(time.RFC3339),
	}
	plan.Messages = appendSubscriptionPlanMessage(plan.Messages, message)
	store.Plans[index] = plan
	err = f.saveSubscriptionPlans(store)
	if err == nil {
		f.recordSubscriptionMessageLocked(plan.ID, now)
	}
	f.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: "message could not be saved"})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(message)
}

func (a *App) handleSubscriptionPlanPublic(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if a.fleet == nil {
		http.NotFound(w, r)
		return
	}
	key, suffix, portal, ok := parseSubscriptionPlanPublicRequest(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if suffix == "message" {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		a.handleSubscriptionPlanMessage(w, r, key)
		return
	}
	if strings.HasPrefix(suffix, "payment/") {
		a.handleSubscriptionPlanPaymentPublic(w, r, key, suffix)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "GET or HEAD required", http.StatusMethodNotAllowed)
		return
	}
	settings := a.manager.settingsSnapshot()
	format := subscriptionFormatPage
	switch suffix {
	case "":
	case "clash":
		format = subscriptionFormatClash
	default:
		var ok bool
		format, ok = subscriptionClientSuffixes["/"+suffix]
		if !ok || !subscriptionClientEnabled(settings, suffix) {
			http.NotFound(w, r)
			return
		}
	}
	f := a.fleet
	f.mu.Lock()
	store, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		f.mu.Unlock()
		http.Error(w, "subscription unavailable", http.StatusServiceUnavailable)
		return
	}
	index := slices.IndexFunc(store.Plans, func(plan subscriptionPlan) bool {
		return plan.Token == key || plan.Slug != "" && plan.Slug == key
	})
	if index < 0 {
		f.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	plan := store.Plans[index]
	defaults := normalizedSubscriptionPlanDefaults(store.Defaults)
	paymentEnabled := false
	if paymentStore, paymentErr := f.loadPaymentStoreLocked(); paymentErr == nil {
		paymentEnabled = paymentStore.Config.Enabled
	}
	f.mu.Unlock()
	route := "page"
	if suffix != "" {
		route = suffix
	}
	a.recordSubscriptionPlanPull(plan.ID, r, route)
	server := subscriptionServerHost(r)
	planBaseURL := subscriptionPlanPrefix + key
	if portal {
		planBaseURL = subscriptionPortalPrefix + key
	}
	snapshot := a.subscriptionPlanSnapshot(plan, settings, planBaseURL, defaults, paymentEnabled)
	page, clash := planURLs(settings, r, plan.Token)
	if portal {
		page, clash = subscriptionPlanPortalURLs(settings, r, defaults, plan)
	}
	links := subscriptionLinks(snapshot, server)
	if len(links) == 0 {
		setSubscriptionHeaders(w, snapshot)
		switch {
		case format == subscriptionFormatClash:
			w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
			_, _ = w.Write([]byte("proxies: []\nproxy-groups: []\nrules:\n  - MATCH,REJECT\n"))
		case format == subscriptionFormatPage && wantsSubscriptionHTML(r):
			if err := renderSubscriptionPageAt(w, r, snapshot, nil, page, clash); err != nil {
				http.Error(w, "subscription unavailable", http.StatusInternalServerError)
			}
		default:
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	a.respondSubscription(w, r, snapshot, format, server,
		func() []subscriptionNode { return links },
		func(nodes []subscriptionNode) error {
			return renderSubscriptionPageAt(w, r, snapshot, nodes, page, clash)
		})
}

func (a *App) subscriptionPlanSnapshot(plan subscriptionPlan, settings Settings, planBaseURL string, defaults subscriptionPlanDefaults, paymentEnabled bool) subscriptionSnapshot {
	now := a.subscriptionPlanTime()
	status := "Active"
	switch {
	case plan.expired(now):
		status = "Expired"
	case plan.suspended(now):
		status = "Suspended"
	}
	support := effectiveSubscriptionPlanSupport(plan, defaults.Support)
	portal := effectiveSubscriptionPlanPortal(plan, defaults.Portal)
	showNodes := subscriptionPortalBool(portal.ShowNodes, true)
	showUsageChart := subscriptionPortalBool(portal.ShowUsageChart, true)
	showSpeedLimit := subscriptionPortalBool(portal.ShowSpeedLimit, true)
	showResetCountdown := subscriptionPortalBool(portal.ShowResetCountdown, true)
	showPayment := subscriptionPortalBool(portal.ShowPayment, true) && paymentEnabled
	showClientGuides := subscriptionPortalBool(portal.ShowClientGuides, true)
	nextResetAt := int64(0)
	if showResetCountdown {
		nextResetAt = nextSubscriptionPlanReset(plan, now)
	}
	speedLimitText := ""
	if showSpeedLimit {
		speedLimitText = subscriptionPlanSpeedLimitText(plan.effectiveUpMbps(), plan.effectiveDownMbps(), plan.effectiveSpeedLimitMode())
	}
	pageTitle := strings.TrimSpace(portal.PageTitle)
	if pageTitle == "" {
		pageTitle = strings.TrimSpace(plan.CustomerName)
	}
	if pageTitle == "" {
		pageTitle = strings.TrimSpace(plan.Name)
	}
	if pageTitle == "" {
		pageTitle = "Subscription info"
	}
	dailyUsage := append([]subscriptionPlanDailyUsage{}, plan.DailyUsage...)
	sort.Slice(dailyUsage, func(i, j int) bool { return dailyUsage[i].Date < dailyUsage[j].Date })
	messages := append([]subscriptionPlanMessage{}, plan.Messages...)
	if len(messages) > subscriptionPlanMaxMessages {
		messages = append([]subscriptionPlanMessage{}, messages[len(messages)-subscriptionPlanMaxMessages:]...)
	}
	snapshot := subscriptionSnapshot{Settings: settings, Username: plan.Name, Token: plan.Token, Plan: &subscriptionPlanSummary{
		Up: plan.Uploaded, Down: plan.Downloaded, Legacy: plan.LegacyCombined, Total: plan.TrafficLimit, Expiry: plan.ExpiryTime, Status: status,
		PlanBaseURL: planBaseURL, PageTitle: pageTitle, CustomerName: strings.TrimSpace(plan.CustomerName),
		Announcement: strings.TrimSpace(portal.Announcement), CustomFooter: strings.TrimSpace(portal.CustomFooter),
		SpeedLimitText: speedLimitText, NextResetAt: nextResetAt, DailyUsage: dailyUsage, Messages: messages,
		Support: support, PaymentEnabled: paymentEnabled, ShowNodes: showNodes, ShowUsageChart: showUsageChart,
		ShowSpeedLimit: showSpeedLimit, ShowResetCountdown: showResetCountdown, ShowPayment: showPayment,
		ShowClientGuides: showClientGuides,
	}}
	if plan.suspended(now) {
		return snapshot
	}
	nodes := make(map[string]fleetSubscriptionNode)
	for _, node := range a.fleetSubscriptionNodes() {
		nodes[node.ID] = node
	}
	for _, member := range plan.Members {
		node, ok := nodes[member.NodeID]
		if !ok || node.Address == "" || node.model.err != nil {
			continue
		}
		published := node.model.inbounds[member.InboundID]
		if published == nil || !supportsSubscriptionPlan(*published) {
			continue
		}
		inbound := *published
		inbound.Traffic = planTrafficStats(node.Traffic[inbound.ID])
		if inboundDepleted(inbound, now.UnixMilli()) {
			continue
		}
		for _, client := range inbound.Clients {
			if client.ID != member.ClientID {
				continue
			}
			usage := node.Traffic[member.usageKey()]
			client.LastOnline = usage.LastOnline
			client.Traffic = planTrafficStats(usage)
			if usage.ExpiryTime > 0 {
				client.ExpiryTime = usage.ExpiryTime
			}
			if clientDepleted(client, now.UnixMilli()) {
				break
			}
			inbound.Notes = fmt.Sprintf("%s / %s", node.Name, valueOr(inbound.Notes, inbound.Name))
			if inbound.Type == "hysteria2" && plan.hasRateLimit() {
				// The client advertises its receive rate for the server's egress cap.
				inbound.Hysteria.Up, inbound.Hysteria.Down = inbound.Hysteria.Down, inbound.Hysteria.Up
			}
			snapshot.Clients = append(snapshot.Clients, subscriptionClient{Inbound: inbound, Client: client, Server: node.Address, NodeStatus: node.subscriptionStatus()})
			break
		}
	}
	return snapshot
}

func planTrafficStats(usage fleet.Usage) TrafficStats {
	return TrafficStats{Up: usage.Up, Down: usage.Down, LegacyCombined: usage.LegacyCombined}
}
