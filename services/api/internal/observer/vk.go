package observer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const vkAPIVersion = "5.199"

// VKClient is a minimal VK community Long Poll + messages.send client.
type VKClient struct {
	Token   string
	GroupID string
	APIBase string
	HTTP    *http.Client
}

// NewVKClient creates a VK API client. It returns nil when VK is not configured.
func NewVKClient(token, groupID, apiBase string, timeout time.Duration) *VKClient {
	if strings.TrimSpace(token) == "" || strings.TrimSpace(groupID) == "" {
		return nil
	}
	if apiBase == "" {
		apiBase = "https://api.vk.com/method"
	}
	return &VKClient{
		Token:   token,
		GroupID: groupID,
		APIBase: strings.TrimRight(apiBase, "/"),
		HTTP:    &http.Client{Timeout: timeout},
	}
}

type vkError struct {
	Code    int    `json:"error_code"`
	Message string `json:"error_msg"`
}

func (e *vkError) Error() string {
	return fmt.Sprintf("vk error %d: %s", e.Code, e.Message)
}

type longPollServer struct {
	Key    string `json:"key"`
	Server string `json:"server"`
	TS     any    `json:"ts"`
}

func scalarString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatInt(int64(t), 10)
	case json.Number:
		return t.String()
	default:
		return fmt.Sprintf("%v", t)
	}
}

// GetLongPollServer requests the community Long Poll endpoint credentials.
func (c *VKClient) GetLongPollServer(ctx context.Context) (server, key, ts string, err error) {
	form := url.Values{}
	form.Set("access_token", c.Token)
	form.Set("group_id", c.GroupID)
	form.Set("v", vkAPIVersion)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.APIBase+"/groups.getLongPollServer", strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", "", "", fmt.Errorf("vk long poll server: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", "", err
	}
	var out struct {
		Response *longPollServer `json:"response"`
		Error    *vkError        `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", "", "", fmt.Errorf("decode vk long poll server: %w", err)
	}
	if out.Error != nil {
		return "", "", "", out.Error
	}
	if out.Response == nil || out.Response.Server == "" || out.Response.Key == "" {
		return "", "", "", fmt.Errorf("vk long poll server: empty response")
	}
	return out.Response.Server, out.Response.Key, scalarString(out.Response.TS), nil
}

// VKMessage is a new message received by the community.
type VKMessage struct {
	ID     int64
	PeerID int64
	FromID int64
	Text   string
}

// Check performs one Long Poll request.
func (c *VKClient) Check(ctx context.Context, server, key, ts string, wait int) (newTS string, messages []VKMessage, failed int, err error) {
	params := url.Values{}
	params.Set("act", "a_check")
	params.Set("key", key)
	params.Set("ts", ts)
	params.Set("wait", strconv.Itoa(wait))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(server, "/")+"/?"+params.Encode(), nil)
	if err != nil {
		return "", nil, 0, err
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: time.Duration(wait+15) * time.Second}
	} else {
		clone := *client
		if clone.Timeout < time.Duration(wait+10)*time.Second {
			clone.Timeout = time.Duration(wait+15) * time.Second
		}
		client = &clone
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, 0, fmt.Errorf("vk long poll check: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", nil, 0, err
	}
	var out struct {
		TS      any               `json:"ts"`
		Failed  int               `json:"failed"`
		Updates []json.RawMessage `json:"updates"`
		Error   *vkError          `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", nil, 0, fmt.Errorf("decode vk long poll: %w", err)
	}
	if out.Error != nil {
		return "", nil, 0, out.Error
	}
	if out.Failed != 0 {
		return scalarString(out.TS), nil, out.Failed, nil
	}
	for _, raw := range out.Updates {
		var update struct {
			Type   string          `json:"type"`
			Object json.RawMessage `json:"object"`
		}
		if err := json.Unmarshal(raw, &update); err != nil || update.Type != "message_new" {
			continue
		}
		msg, ok := parseVKMessage(update.Object)
		if ok {
			messages = append(messages, msg)
		}
	}
	return scalarString(out.TS), messages, 0, nil
}

type vkMessageBody struct {
	ID     int64  `json:"id"`
	PeerID int64  `json:"peer_id"`
	FromID int64  `json:"from_id"`
	Text   string `json:"text"`
}

func parseVKMessage(object json.RawMessage) (VKMessage, bool) {
	var wrapper struct {
		Message vkMessageBody `json:"message"`
	}
	if err := json.Unmarshal(object, &wrapper); err == nil && wrapper.Message.PeerID != 0 {
		return VKMessage{
			ID:     wrapper.Message.ID,
			PeerID: wrapper.Message.PeerID,
			FromID: wrapper.Message.FromID,
			Text:   strings.TrimSpace(wrapper.Message.Text),
		}, true
	}
	var body vkMessageBody
	if err := json.Unmarshal(object, &body); err == nil && body.PeerID != 0 {
		return VKMessage{ID: body.ID, PeerID: body.PeerID, FromID: body.FromID, Text: strings.TrimSpace(body.Text)}, true
	}
	return VKMessage{}, false
}

// SendMessage sends a text message to a VK peer.
func (c *VKClient) SendMessage(ctx context.Context, peerID int64, text string) error {
	form := url.Values{}
	form.Set("access_token", c.Token)
	form.Set("peer_id", strconv.FormatInt(peerID, 10))
	form.Set("random_id", strconv.FormatInt(time.Now().UnixNano(), 10))
	form.Set("message", text)
	form.Set("disable_mentions", "1")
	form.Set("v", vkAPIVersion)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.APIBase+"/messages.send", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("vk send message: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	var out struct {
		Error *vkError `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return fmt.Errorf("decode vk send response: %w", err)
	}
	if out.Error != nil {
		return out.Error
	}
	return nil
}
