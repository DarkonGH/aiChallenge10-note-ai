#!/usr/bin/env bash
# One-time VPS bootstrap for Note AI. Run as root on the server:
#   sudo bash deploy/bootstrap.sh
# It creates the service user, directories, the systemd unit and a .env stub.
set -euo pipefail

APP_DIR=/opt/note-ai
SERVICE_USER=noteai

if [ "$(id -u)" -ne 0 ]; then
	echo "bootstrap: run as root" >&2
	exit 1
fi

if ! id "$SERVICE_USER" >/dev/null 2>&1; then
	useradd --system --create-home --shell /usr/sbin/nologin "$SERVICE_USER"
fi

install -d -o "$SERVICE_USER" -g "$SERVICE_USER" "$APP_DIR" "$APP_DIR/data" "$APP_DIR/web"

if [ ! -f "$APP_DIR/.env" ]; then
	umask 077
	cat >"$APP_DIR/.env" <<'EOF'
NOTEAI_ADDR=127.0.0.1:8080
NOTEAI_DB=/opt/note-ai/data/notes.db
NOTEAI_API_TOKEN=
NOTEAI_REGISTRATION=code
NOTEAI_REGISTRATION_CODE=change-me
NOTEAI_DEFAULT_TZ=Europe/Moscow
LLM_BASE_URL=https://opencode.ai/inference/openai/v1
LLM_MODEL=opencode-go/deepseek-v4.1-flash
OPENAI_API_KEY=change-me
LLM_EXTRA_HEADERS=x-opencode-session: note-ai
NOTEAI_CONTEXT_NOTES=5
NOTEAI_CONTEXT_CHARS=6000
NOTEAI_REQUEST_TIMEOUT=120s
EOF
	chown "$SERVICE_USER:$SERVICE_USER" "$APP_DIR/.env"
	echo "bootstrap: created $APP_DIR/.env — fill in the real key"
fi

install -m 0644 "$(dirname "$0")/note-ai.service" /etc/systemd/system/note-ai.service
systemctl daemon-reload
systemctl enable note-ai

if [ -f "$(dirname "$0")/nginx.conf" ]; then
	NGINX_DOMAIN="${NOTEAI_DOMAIN:-_}"
	install -d /etc/nginx/sites-available /etc/nginx/sites-enabled /etc/nginx/conf.d
	sed "s/__NOTEAI_DOMAIN__/$NGINX_DOMAIN/" "$(dirname "$0")/nginx.conf" \
		> /etc/nginx/sites-available/note-ai.conf
	ln -sf /etc/nginx/sites-available/note-ai.conf /etc/nginx/sites-enabled/note-ai.conf
	install -m 0644 "$(dirname "$0")/nginx-limits.conf" /etc/nginx/conf.d/note-ai-limits.conf
	echo "bootstrap: nginx site installed for '$NGINX_DOMAIN'"
	if command -v nginx >/dev/null 2>&1; then
		nginx -t && systemctl reload nginx || true
	fi
	echo "bootstrap: HTTPS one-time: certbot --nginx -d $NGINX_DOMAIN"
fi

echo "bootstrap: done. Deploy the first release with GitHub Actions, then:"
echo "  systemctl start note-ai && curl -fsS http://127.0.0.1:8080/healthz"
