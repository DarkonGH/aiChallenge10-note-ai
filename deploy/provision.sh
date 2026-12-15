#!/usr/bin/env bash
# Поднимает Note AI на чистом VPS одной командой (запускается с ноутбука).
#
#   deploy/provision.sh --host root@<IP> --domain <домен> --env-file ~/.env
#   deploy/provision.sh --host noteai-vps --domain 87-247-142-229.sslip.io --env-file ~/.env
#
# Что делает (идемпотентно):
#   1. проверяет SSH-доступ;
#   2. ставит nginx и certbot (apt);
#   3. копирует deploy/ из репозитория (без .DS_Store и ._*);
#   4. запускает bootstrap.sh: пользователь noteai, каталоги, systemd-юнит,
#      nginx-сайт и лимиты запросов;
#   5. пишет /opt/note-ai/.env из локального env-файла (секреты идут по stdin,
#      в репозиторий и логи не попадают);
#   6. выпускает сертификат Let's Encrypt через certbot (если его ещё нет);
#   7. собирает релиз (deploy/build-release.sh), заливает и запускает сервис;
#   8. проверяет /healthz по публичному HTTPS-адресу.
#
# Секреты берутся из переменных окружения или из --env-file (строки export KEY=VALUE).
# Обязателен только OPENAI_API_KEY; остальное имеет значения по умолчанию.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"

HOST=""
USER_NAME=""
DOMAIN=""
ENV_FILE="${HOME}/.env"
SSH_KEY=""
SKIP_BUILD=0
SKIP_TLS=0

usage() {
	sed -n '2,26p' "$0" | sed 's/^# \{0,1\}//'
	cat <<'EOF'

Options:
  --host HOST        SSH target: alias from ~/.ssh/config or user@IP (required)
  --user USER        Prepended to HOST when HOST has no user@
  --domain DOMAIN    Public domain (default: <ip-with-dashes>.sslip.io for IPv4)
  --env-file FILE    Local env file with secrets (default: ~/.env)
  --ssh-key FILE     Private SSH key for this host (optional)
  --skip-build       Only prepare the server, skip release build/deploy
  --skip-tls         Skip certbot (HTTP only; for tests without public DNS)
  -h, --help         Show this help
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
	--host)
		HOST="${2:-}"
		shift 2
		;;
	--user)
		USER_NAME="${2:-}"
		shift 2
		;;
	--domain)
		DOMAIN="${2:-}"
		shift 2
		;;
	--env-file)
		ENV_FILE="${2:-}"
		shift 2
		;;
	--ssh-key)
		SSH_KEY="${2:-}"
		shift 2
		;;
	--skip-build)
		SKIP_BUILD=1
		shift
		;;
	--skip-tls)
		SKIP_TLS=1
		shift
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		echo "provision: unknown argument: $1" >&2
		usage >&2
		exit 2
		;;
	esac
done

if [ -z "$HOST" ]; then
	echo "provision: --host is required" >&2
	usage >&2
	exit 2
fi
if [ -n "$USER_NAME" ]; then
	case "$HOST" in
	*@*) ;;
	*) HOST="$USER_NAME@$HOST" ;;
	esac
fi

SSH_OPTS=(-o BatchMode=yes -o ConnectTimeout=15 -o StrictHostKeyChecking=accept-new)
SCP_OPTS=(-o BatchMode=yes -o ConnectTimeout=15 -o StrictHostKeyChecking=accept-new)
if [ -n "$SSH_KEY" ]; then
	SSH_OPTS+=(-i "$SSH_KEY")
	SCP_OPTS+=(-i "$SSH_KEY")
fi

ssh_remote() { ssh "${SSH_OPTS[@]}" "$HOST" "$@"; }

# Значение из окружения или из --env-file (последнее вхождение строки KEY=VALUE).
env_value() {
	local name="$1" def="${2:-}" val=""
	val="$(printenv "$name" 2>/dev/null || true)"
	if [ -z "$val" ] && [ -f "$ENV_FILE" ]; then
		val="$(grep -E "^[[:space:]]*(export[[:space:]]+)?${name}=" "$ENV_FILE" 2>/dev/null | tail -n 1 | sed -E "s/^[[:space:]]*(export[[:space:]]+)?${name}=//" || true)"
		val="${val%\"}"
		val="${val#\"}"
		val="${val%\'}"
		val="${val#\'}"
	fi
	printf '%s' "${val:-$def}"
}

echo "provision: checking SSH to $HOST"
if ! ssh_remote true; then
	echo "provision: cannot connect via SSH to $HOST" >&2
	exit 1
fi

if [ -z "$DOMAIN" ]; then
	REMOTE_IP="$(ssh_remote 'hostname -I 2>/dev/null | awk "{print \$1}"' | tr -d '\r')"
	case "$REMOTE_IP" in
	*.*.*.*) DOMAIN="$(printf '%s' "$REMOTE_IP" | tr '.' '-').sslip.io" ;;
	*)
		echo "provision: --domain is required (could not detect IPv4 of $HOST)" >&2
		exit 2
		;;
	esac
fi
if ! printf '%s' "$DOMAIN" | grep -Eq '^[A-Za-z0-9.-]+$'; then
	echo "provision: invalid domain: $DOMAIN" >&2
	exit 2
fi

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/note-ai-provision.XXXXXX")"
trap 'rm -rf "$TMP_DIR"' EXIT

echo "provision: installing nginx + certbot on $HOST"
ssh_remote 'export DEBIAN_FRONTEND=noninteractive; apt-get update -qq >/dev/null; apt-get install -y -qq nginx certbot python3-certbot-nginx curl ca-certificates >/dev/null'
ssh_remote 'systemctl enable --now nginx >/dev/null 2>&1 || true'

echo "provision: copying deploy/ to /root/note-ai-deploy"
COPYFILE_DISABLE=1 tar --no-xattrs -C "$ROOT" --exclude='.DS_Store' --exclude='._*' -czf - deploy |
	ssh_remote 'rm -rf /root/note-ai-deploy && mkdir -p /root/note-ai-deploy && tar -xzf - -C /root/note-ai-deploy --strip-components=1'

echo "provision: running bootstrap.sh (domain=$DOMAIN)"
ssh_remote "NOTEAI_DOMAIN='$DOMAIN' bash /root/note-ai-deploy/bootstrap.sh"

# --- .env: секреты пишутся на сервер через stdin, никогда не попадают в git/логи ---
OPENAI_KEY="$(env_value OPENAI_API_KEY "")"
GENERATED_CODE=""
REMOTE_ENV_OK="$(ssh_remote 'test -f /opt/note-ai/.env && grep -q "^OPENAI_API_KEY=." /opt/note-ai/.env && ! grep -q "^OPENAI_API_KEY=change-me" /opt/note-ai/.env && echo yes || echo no' | tr -d '\r')"
if [ -z "$OPENAI_KEY" ] || [ "$OPENAI_KEY" = "change-me" ]; then
	if [ "$REMOTE_ENV_OK" = "yes" ]; then
		echo "provision: OPENAI_API_KEY is not set locally; keeping existing /opt/note-ai/.env"
	else
		echo "provision: OPENAI_API_KEY not found in environment or $ENV_FILE" >&2
		exit 2
	fi
else
	LLM_BASE_URL_V="$(env_value LLM_BASE_URL 'https://opencode.ai/inference/openai/v1')"
	LLM_MODEL_V="$(env_value LLM_MODEL 'opencode-go/deepseek-v4.1-flash')"
	LLM_EXTRA_HEADERS_V="$(env_value LLM_EXTRA_HEADERS 'x-opencode-session: note-ai')"
	REGISTRATION_V="$(env_value NOTEAI_REGISTRATION 'open')"
	REGISTRATION_CODE_V="$(env_value NOTEAI_REGISTRATION_CODE '')"
	REGISTRATION_V="$(printf '%s' "$REGISTRATION_V" | tr '[:upper:]' '[:lower:]')"
	case "$REGISTRATION_V" in
	open | code | closed) ;;
	*) REGISTRATION_V=open ;;
	esac
	if [ "$REGISTRATION_V" = "code" ] && [ -z "$REGISTRATION_CODE_V" ]; then
		REGISTRATION_CODE_V="noteai-$(openssl rand -hex 4)"
		GENERATED_CODE="$REGISTRATION_CODE_V"
	fi

	ENV_OUT="$TMP_DIR/remote.env"
	umask 077
	{
		printf 'NOTEAI_ADDR=127.0.0.1:8080\n'
		printf 'NOTEAI_DB=/opt/note-ai/data/notes.db\n'
		printf 'NOTEAI_API_TOKEN=\n'
		printf 'NOTEAI_REGISTRATION=%s\n' "$REGISTRATION_V"
		printf 'NOTEAI_REGISTRATION_CODE=%s\n' "$REGISTRATION_CODE_V"
		printf 'NOTEAI_DEFAULT_TZ=%s\n' "$(env_value NOTEAI_DEFAULT_TZ 'Europe/Moscow')"
		printf 'LLM_BASE_URL=%s\n' "$LLM_BASE_URL_V"
		printf 'LLM_MODEL=%s\n' "$LLM_MODEL_V"
		printf 'OPENAI_API_KEY=%s\n' "$OPENAI_KEY"
		printf 'LLM_EXTRA_HEADERS=%s\n' "$LLM_EXTRA_HEADERS_V"
		printf 'NOTEAI_CONTEXT_NOTES=%s\n' "$(env_value NOTEAI_CONTEXT_NOTES '5')"
		printf 'NOTEAI_CONTEXT_CHARS=%s\n' "$(env_value NOTEAI_CONTEXT_CHARS '6000')"
		printf 'NOTEAI_REQUEST_TIMEOUT=%s\n' "$(env_value NOTEAI_REQUEST_TIMEOUT '120s')"
	} >"$ENV_OUT"
	umask 022

	ssh_remote 'umask 077 && cat > /opt/note-ai/.env.new && chown noteai:noteai /opt/note-ai/.env.new && chmod 600 /opt/note-ai/.env.new && mv /opt/note-ai/.env.new /opt/note-ai/.env' <"$ENV_OUT"
	rm -f "$ENV_OUT"
fi

# --- HTTPS: один раз выпускаем сертификат, дальше certbot продлевает его сам ---
if [ "$SKIP_TLS" -eq 0 ]; then
	echo "provision: ensuring TLS certificate for $DOMAIN"
	ssh_remote "if [ ! -f '/etc/letsencrypt/live/$DOMAIN/fullchain.pem' ]; then
		certbot --nginx -d '$DOMAIN' --non-interactive --agree-tos --register-unsafely-without-email --redirect
		echo 'provision: issued certificate for $DOMAIN'
	else
		echo 'provision: certificate already exists'
	fi
	nginx -t >/dev/null
	systemctl reload nginx"
fi

# --- первый релиз: собрать локально, залить, распаковать, запустить ---
if [ "$SKIP_BUILD" -eq 0 ]; then
	echo "provision: building release"
	TGZ="$TMP_DIR/note-ai-release.tgz"
	"$ROOT/deploy/build-release.sh" "$TGZ"

	echo "provision: uploading release to $HOST"
	scp "${SCP_OPTS[@]}" "$TGZ" "$HOST:/tmp/note-ai-release.tgz"

	ssh_remote 'set -euo pipefail
		rm -rf /opt/note-ai/web
		tar -xzf /tmp/note-ai-release.tgz -C /opt/note-ai
		rm -f /tmp/note-ai-release.tgz
		chown noteai:noteai /opt/note-ai
		chmod 755 /opt/note-ai
		chown noteai:noteai /opt/note-ai/note-ai
		chmod +x /opt/note-ai/note-ai
		chown -R noteai:noteai /opt/note-ai/web
		systemctl restart note-ai
		ok=0
		for i in $(seq 1 30); do
			if curl -fsS http://127.0.0.1:8080/healthz >/dev/null 2>&1; then ok=1; break; fi
			sleep 1
		done
		if [ "$ok" != 1 ]; then
			echo "provision: service did not become healthy" >&2
			systemctl --no-pager status note-ai || true
			journalctl -u note-ai -n 40 --no-pager || true
			exit 1
		fi
		echo "provision: service is healthy"'

	if [ "$SKIP_TLS" -eq 0 ]; then
		SITE_URL="https://$DOMAIN"
	else
		SITE_URL="http://$DOMAIN"
	fi
	HEALTH_OK=0
	for i in 1 2 3 4 5; do
		if HEALTH_OUT="$(curl -fsS --max-time 15 "$SITE_URL/healthz" 2>/dev/null)"; then
			HEALTH_OK=1
			break
		fi
		sleep 2
	done
	if [ "$HEALTH_OK" -ne 1 ]; then
		echo "provision: public healthcheck failed: $SITE_URL/healthz" >&2
		exit 1
	fi
fi

echo
echo "provision: done"
echo "  site:   https://$DOMAIN"
if [ "${HEALTH_OK:-0}" -eq 1 ]; then
	echo "  health: $HEALTH_OUT"
fi
if [ -n "$GENERATED_CODE" ]; then
	echo "  registration code: $GENERATED_CODE (saved in /opt/note-ai/.env)"
fi
echo "  next deploys: push to main runs .github/workflows/deploy.yml"
