#!/usr/bin/env bash
# Серверная часть настройки VPS Note AI. Запускается от root.
# Обычно вызывается из deploy/provision.sh (одна команда с ноутбука), но можно и вручную:
#   apt-get install -y nginx certbot python3-certbot-nginx
#   NOTEAI_DOMAIN=<домен> bash deploy/bootstrap.sh
# Скрипт идемпотентен: повторный запуск ничего не ломает и не затирает HTTPS-конфиг.
set -euo pipefail

APP_DIR=/opt/note-ai
SERVICE_USER=noteai

if [ "$(id -u)" -ne 0 ]; then
	echo "bootstrap: run as root" >&2
	exit 1
fi

if ! command -v nginx >/dev/null 2>&1; then
	echo "bootstrap: nginx is not installed; run apt-get install -y nginx certbot python3-certbot-nginx" >&2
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
systemctl enable note-ai >/dev/null

NGINX_DOMAIN="${NOTEAI_DOMAIN:-_}"
SITE=/etc/nginx/sites-available/note-ai.conf
CERT_FILE="/etc/letsencrypt/live/$NGINX_DOMAIN/fullchain.pem"

install -d /etc/nginx/sites-available /etc/nginx/sites-enabled /etc/nginx/conf.d
if [ -f "$SITE" ] && grep -q 'managed by Certbot' "$SITE" && [ -f "$CERT_FILE" ]; then
	# Конфиг уже переписан certbot под HTTPS (443 + редирект с 80) — не трогаем.
	echo "bootstrap: nginx site already has HTTPS (certbot), keeping as is"
else
	sed "s/__NOTEAI_DOMAIN__/$NGINX_DOMAIN/g" "$(dirname "$0")/nginx.conf" \
		> /etc/nginx/sites-available/note-ai.conf
	echo "bootstrap: nginx site installed for '$NGINX_DOMAIN'"
fi
ln -sf "$SITE" /etc/nginx/sites-enabled/note-ai.conf
rm -f /etc/nginx/sites-enabled/default
install -m 0644 "$(dirname "$0")/nginx-limits.conf" /etc/nginx/conf.d/note-ai-limits.conf

nginx -t
systemctl enable nginx >/dev/null 2>&1 || true
systemctl reload nginx 2>/dev/null || systemctl restart nginx

echo "bootstrap: done (user=$SERVICE_USER, app=$APP_DIR, domain=$NGINX_DOMAIN)"
