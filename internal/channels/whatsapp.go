package channels

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ImJafran/aeon/internal/bus"
)

const (
	WhatsAppChannelName = "whatsapp"
	whatsappAPIBase     = "https://graph.facebook.com/v21.0"
	whatsappMaxLen      = 4096
)

// WhatsAppChannel uses Meta's Cloud API for WhatsApp Business messaging.
type WhatsAppChannel struct {
	phoneNumberID string
	accessToken   string
	verifyToken   string
	appSecret     string
	listenAddr    string
	logger        *slog.Logger
	msgBus        *bus.MessageBus
	server        *http.Server
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	client        *http.Client
}

func NewWhatsApp(phoneNumberID, accessToken, verifyToken, appSecret, listenAddr string, logger *slog.Logger) *WhatsAppChannel {
	if listenAddr == "" {
		listenAddr = ":8443"
	}
	return &WhatsAppChannel{
		phoneNumberID: phoneNumberID,
		accessToken:   accessToken,
		verifyToken:   verifyToken,
		appSecret:     appSecret,
		listenAddr:    listenAddr,
		logger:        logger,
		client:        &http.Client{Timeout: 30 * time.Second},
	}
}

func (wa *WhatsAppChannel) Name() string { return WhatsAppChannelName }

func (wa *WhatsAppChannel) Start(ctx context.Context, msgBus *bus.MessageBus) error {
	wa.msgBus = msgBus
	srvCtx, cancel := context.WithCancel(ctx)
	wa.cancel = cancel

	mux := http.NewServeMux()
	mux.HandleFunc("/webhook", wa.handleWebhook)

	wa.server = &http.Server{
		Addr:    wa.listenAddr,
		Handler: mux,
		BaseContext: func(_ net.Listener) context.Context {
			return srvCtx
		},
	}

	// Subscribe to outbound messages
	wa.wg.Add(1)
	go func() {
		defer wa.wg.Done()
		sub := msgBus.Subscribe()
		for {
			select {
			case <-srvCtx.Done():
				return
			case msg := <-sub:
				if msg.Channel != WhatsAppChannelName {
					continue
				}
				if msg.Metadata != nil && msg.Metadata[bus.MetaStatus] == "true" {
					continue
				}
				wa.sendMessage(msg)
			}
		}
	}()

	// Start HTTP server
	ln, err := net.Listen("tcp", wa.listenAddr)
	if err != nil {
		cancel()
		return fmt.Errorf("whatsapp listen: %w", err)
	}

	wa.wg.Add(1)
	go func() {
		defer wa.wg.Done()
		if err := wa.server.Serve(ln); err != nil && err != http.ErrServerClosed {
			wa.logger.Error("whatsapp server error", "error", err)
		}
	}()

	if wa.appSecret == "" {
		wa.logger.Warn("whatsapp app_secret not set — inbound webhook signatures are NOT verified; anyone who reaches this endpoint can inject messages")
	}

	wa.logger.Info("whatsapp channel started", "addr", wa.listenAddr)
	return nil
}

func (wa *WhatsAppChannel) Stop() {
	if wa.cancel != nil {
		wa.cancel()
	}
	if wa.server != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		wa.server.Shutdown(shutCtx)
	}
	wa.wg.Wait()
}

func (wa *WhatsAppChannel) handleWebhook(rw http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		wa.handleVerification(rw, r)
	case http.MethodPost:
		wa.handleInbound(rw, r)
	default:
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleVerification responds to Meta's webhook verification challenge.
func (wa *WhatsAppChannel) handleVerification(rw http.ResponseWriter, r *http.Request) {
	mode := r.URL.Query().Get("hub.mode")
	token := r.URL.Query().Get("hub.verify_token")
	challenge := r.URL.Query().Get("hub.challenge")

	if mode == "subscribe" && token == wa.verifyToken {
		rw.WriteHeader(http.StatusOK)
		rw.Write([]byte(challenge))
		wa.logger.Info("whatsapp webhook verified")
	} else {
		http.Error(rw, "forbidden", http.StatusForbidden)
	}
}

// verifySignature validates Meta's X-Hub-Signature-256 header (an HMAC-SHA256 of
// the raw request body keyed by the app secret) using a constant-time compare.
// If no app secret is configured, verification is skipped (fail-open) — a startup
// warning is emitted so operators know the endpoint is unauthenticated.
func (wa *WhatsAppChannel) verifySignature(header string, body []byte) bool {
	if wa.appSecret == "" {
		return true
	}
	const prefix = "sha256="
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	want, err := hex.DecodeString(strings.TrimPrefix(header, prefix))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(wa.appSecret))
	mac.Write(body)
	return hmac.Equal(want, mac.Sum(nil))
}

// handleInbound processes incoming WhatsApp messages from Meta's webhook.
func (wa *WhatsAppChannel) handleInbound(rw http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(rw, "bad request", http.StatusBadRequest)
		return
	}

	// Verify Meta's HMAC signature over the raw body. Without this, anyone who
	// learns the public webhook URL can POST forged messages that drive the agent.
	if !wa.verifySignature(r.Header.Get("X-Hub-Signature-256"), body) {
		wa.logger.Warn("whatsapp inbound rejected: invalid signature")
		http.Error(rw, "forbidden", http.StatusForbidden)
		return
	}

	// Always respond 200 to Meta quickly
	rw.WriteHeader(http.StatusOK)

	var payload waWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		wa.logger.Error("whatsapp parse error", "error", err)
		return
	}

	for _, entry := range payload.Entry {
		for _, change := range entry.Changes {
			if change.Field != "messages" {
				continue
			}
			for _, msg := range change.Value.Messages {
				wa.processInboundMessage(msg)
			}
		}
	}
}

func (wa *WhatsAppChannel) processInboundMessage(msg waMessage) {
	if msg.Type != "text" || msg.Text == nil {
		return
	}

	content := msg.Text.Body
	if content == "" {
		return
	}

	wa.msgBus.Publish(bus.InboundMessage{
		Channel:   WhatsAppChannelName,
		ChatID:    msg.From,
		UserID:    msg.From,
		Content:   content,
		MediaType: bus.MediaText,
		Timestamp: time.Now(),
	})

	wa.logger.Info("whatsapp message received", "from", msg.From)
}

func (wa *WhatsAppChannel) sendMessage(msg bus.OutboundMessage) {
	if msg.ChatID == "" || (msg.Content == "" && len(msg.Attachments) == 0) {
		return
	}

	// Send attachments
	for _, att := range msg.Attachments {
		if err := wa.sendMedia(msg.ChatID, att); err != nil {
			wa.logger.Error("whatsapp media send failed", "error", err, "to", msg.ChatID, "file", att.FilePath)
		}
	}

	// Send text content
	if msg.Content == "" {
		return
	}

	chunks := chunkMessage(msg.Content, whatsappMaxLen)
	for _, chunk := range chunks {
		payload := map[string]interface{}{
			"messaging_product": "whatsapp",
			"to":                msg.ChatID,
			"type":              "text",
			"text": map[string]string{
				"body": chunk,
			},
		}

		data, _ := json.Marshal(payload)
		url := fmt.Sprintf("%s/%s/messages", whatsappAPIBase, wa.phoneNumberID)

		req, err := http.NewRequest("POST", url, bytes.NewReader(data))
		if err != nil {
			wa.logger.Error("whatsapp request build failed", "error", err)
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+wa.accessToken)

		resp, err := wa.client.Do(req)
		if err != nil {
			wa.logger.Error("whatsapp send failed", "error", err, "to", msg.ChatID)
			continue
		}
		resp.Body.Close()

		if resp.StatusCode >= 400 {
			wa.logger.Error("whatsapp API error", "status", resp.StatusCode, "to", msg.ChatID)
		}
	}
}

// uploadMedia uploads a file to Meta's media endpoint and returns the media ID.
func (wa *WhatsAppChannel) uploadMedia(filePath, mimeType string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("opening file: %w", err)
	}
	defer f.Close()

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	w.WriteField("messaging_product", "whatsapp")
	w.WriteField("type", mimeType)

	part, err := w.CreateFormFile("file", filepath.Base(filePath))
	if err != nil {
		return "", fmt.Errorf("creating form file: %w", err)
	}
	if _, err := io.Copy(part, f); err != nil {
		return "", fmt.Errorf("copying file data: %w", err)
	}
	w.Close()

	url := fmt.Sprintf("%s/%s/media", whatsappAPIBase, wa.phoneNumberID)
	req, err := http.NewRequest("POST", url, &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+wa.accessToken)

	resp, err := wa.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("upload failed (%d): %s", resp.StatusCode, string(body))
	}

	var result struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", fmt.Errorf("parsing upload response: %w", err)
	}
	return result.ID, nil
}

// sendMedia uploads a file then sends it as a media message.
func (wa *WhatsAppChannel) sendMedia(chatID string, att bus.Attachment) error {
	mediaID, err := wa.uploadMedia(att.FilePath, att.MIMEType)
	if err != nil {
		return fmt.Errorf("uploading media: %w", err)
	}

	mediaType := resolveWAMediaType(att.MIMEType)

	mediaObj := map[string]string{"id": mediaID}
	if att.Caption != "" {
		mediaObj["caption"] = att.Caption
	}
	if mediaType == "document" {
		mediaObj["filename"] = filepath.Base(att.FilePath)
	}

	payload := map[string]interface{}{
		"messaging_product": "whatsapp",
		"to":                chatID,
		"type":              mediaType,
		mediaType:           mediaObj,
	}

	data, _ := json.Marshal(payload)
	url := fmt.Sprintf("%s/%s/messages", whatsappAPIBase, wa.phoneNumberID)

	req, err := http.NewRequest("POST", url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+wa.accessToken)

	resp, err := wa.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("send media failed (%d): %s", resp.StatusCode, string(body))
	}
	return nil
}

// resolveWAMediaType maps a MIME type to a WhatsApp media type.
func resolveWAMediaType(mimeType string) string {
	switch {
	case strings.HasPrefix(mimeType, "image/"):
		return "image"
	case strings.HasPrefix(mimeType, "video/"):
		return "video"
	case strings.HasPrefix(mimeType, "audio/"):
		return "audio"
	default:
		return "document"
	}
}

// --- WhatsApp Cloud API types ---

type waWebhookPayload struct {
	Entry []waEntry `json:"entry"`
}

type waEntry struct {
	Changes []waChange `json:"changes"`
}

type waChange struct {
	Field string  `json:"field"`
	Value waValue `json:"value"`
}

type waValue struct {
	Messages []waMessage `json:"messages"`
}

type waMessage struct {
	From string  `json:"from"`
	Type string  `json:"type"`
	Text *waText `json:"text,omitempty"`
}

type waText struct {
	Body string `json:"body"`
}
