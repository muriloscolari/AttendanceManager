# AGENTS.md — Guia de Arquitetura e Convenções do Entriq (AttendanceManager)

Este documento orienta agentes de IA e desenvolvedores que trabalham no repositório **Entriq (`AttendanceManager`)**. Siga estas convenções, invariantes de segurança e fluxos de verificação em qualquer alteração.

---

## 1. Visão Geral e Mudança de Arquitetura

O **Entriq** (anteriormente QRPass) é uma aplicação web SaaS para gerenciamento de eventos, emissão de convites com QR Code único, venda de ingressos via **Pix** e controle de portaria via scanner web em tempo real.

> **Mudança de Arquitetura (`feat/go-backend`):** O backend foi migrado de um monolito Python/Flask (`app/`) para uma **arquitetura políglota em dois serviços separados**, mantendo o frontend SSR preservado:
> 1. **`services/api` (Go):** API principal, regras de negócio, autenticação, banco PostgreSQL, check-in atômico, storage S3/Backblaze B2, pagamentos/webhooks Pix e renderização do frontend SSR.
> 2. **`services/media` (Python FastAPI):** microserviço interno **100% stateless** (sem acesso ao banco de dados e sem porta exposta no host), dedicado exclusivamente à renderização de convites em imagem (`Pillow` + `qrcode`) e relatórios PDF (`fpdf2` + `matplotlib`).

*(O backend Python/Flask legado foi removido definitivamente; todo o código ativo roda a partir de `services/api/` e `services/media/`.)*

---

## 2. Stack Atual

- **API & Web Server (`services/api/`):** Go (`go-chi/chi/v5`), `pgx/v5` + migrations SQL embutidas (`services/api/migrations/001_initial.sql` a `007_sales_conversion.sql`)
- **Banco de Dados:** PostgreSQL 15+ (`postgres:15-alpine`)
- **Autenticação & Segurança:**
  - **JWT (`golang-jwt/jwt/v5`)**: Access + Refresh Tokens aceitos tanto via **cookie `HttpOnly`** (sessão web) quanto via header **`Authorization: Bearer`** (`/api/v1/auth/*` para app mobile/API)
  - Compatibilidade de login com hashes legados Werkzeug (`scrypt` / `pbkdf2:sha256`) além de `bcrypt` para novos usuários
  - Middleware global de **Security Headers + CSP**, limite de payload (`10 MB`), **CSRF** (double-submit cookie/header com isenção para `/webhooks/` e `/api/v1/`), proteção **anti-open-redirect** e **anti-path-traversal** em `/persistent/`
  - **Rate limit** em memória para login/signup/API e rotas de pagamento; `TRUST_PROXY_COUNT` controla se `X-Forwarded-For` é aceito
  - **Refresh tokens rotativos**: JTI persistido em `refresh_session`, revogado no logout e rotação com detecção de reuso
- **Pagamentos:**
  - **Mercado Pago (Principal):** Checkout Transparente Pix (`/v1/payments`) + OAuth 2.0 PKCE Marketplace (`/integrations/mercadopago/*` e `/oauth/mercadopago/*`), tokens cifrados em repouso com **Fernet** (`TOKEN_ENCRYPTION_KEY`), renovação automática com lock `FOR UPDATE`, validação de webhook `x-signature` HMAC-SHA256 e checagem de invariantes (`collector_id`, `external_reference`, `transaction_amount`, `live_mode`).
  - **AbacatePay v2:** `/transparents/create` e `/transparents/check` com valores em **centavos (`BIGINT` / `int64`)** e validação de webhook em tempo constante.
- **Armazenamento:** Backblaze B2 / S3 (`aws-sdk-go-v2`) com cache em memória limitado (64 MB) e fallback em disco local (`STORAGE_BASE_PATH`). Em produção: bucket B2 `qrpass` (`party_logos/`, `payment_qrcodes/`); o volume Docker fica vazio.
- **Frontend:** Templates HTML de `main` portados para **`pongo2/v6`** e estáticos (`services/api/web/{templates,static}`), embutidos no binário Go via `embed.FS`
- **Media Service (`services/media/`):** Python 3.12, FastAPI + Uvicorn, `Pillow`, `qrcode`, `fpdf2`, `matplotlib`, autenticado via `X-Internal-Token` na rede interna do Docker (`http://media:8000`)
- **Deploy / Containers:** `docker-compose.yml` orquestrando `api`, `media` (rede interna apenas) e `db`, com `read_only: true`, `cap_drop: ALL` e `no-new-privileges: true`

---

## 3. Estrutura do Repositório

```text
services/
├── api/                         # Backend principal + SSR em Go
│   ├── cmd/api/main.go          # Entrypoint, slog JSON, migrations, graceful shutdown
│   ├── embed.go                 # embed.FS de web/templates e web/static
│   ├── migrations/              # SQL idempotente (001..005, aplicado em ordem)
│   ├── internal/
│   │   ├── auth/                # JWT (Bearer + Cookie), bcrypt + Werkzeug legacy verify
│   │   ├── config/              # Config tipada via env + allowlist de fontes
│   │   ├── database/            # Pool pgx/v5 e runner de migrations
│   │   ├── handlers/            # Rotas HTTP SSR, AJAX, /api/v1/* e webhooks
│   │   ├── mediaclient/         # Cliente HTTP interno para services/media
│   │   ├── models/              # User, Party, Guest, PartyStats (valores em centavos)
│   │   ├── payment/             # Cliente AbacatePay v2 e validação HMAC de webhook
│   │   ├── repository/          # Queries Postgres + AtomicCheckIn
│   │   ├── security/            # Headers/CSP, CSRF, MaxBody, SafeRedirectTarget
│   │   ├── storage/             # S3/Backblaze B2, cache LRU, compressão/validação de imagem
│   │   └── web/                 # Renderer pongo2/v6 + flash cookies
│   └── web/                     # Templates HTML (pongo2) e assets estáticos (Entriq)
└── media/                       # Microserviço stateless de mídia em Python
    ├── app/
    │   ├── main.py              # FastAPI (/healthz, /render/invite, /render/pdf)
    │   ├── invite_renderer.py   # Pillow + qrcode + extração de cores vibrantes
    │   └── pdf_renderer.py      # fpdf2 + matplotlib (gráfico de comparecimento)
    ├── fonts/                   # Fontes .ttf permitidas para convites
    └── tests/                   # Testes pytest do media service
tests/
└── parity/                      # Suíte black-box de paridade e segurança (HTTP)
docs/                            # MIGRATION.md, OPERATIONS.md, nginx.conf.example
.golangci.yml                    # Configuração do linter Go
.github/workflows/ci.yml         # CI: lint, testes+Postgres, cobertura, govulncheck e paridade
.github/workflows/docker-publish.yml  # Publica as imagens api e media no GHCR
docker-compose.yml               # Orquestração: api + media + db
```

---

## 4. Invariantes Críticas de Domínio e Segurança

1. **Check-in atômico:** sempre usar `Repo.AtomicCheckIn` (`UPDATE guest SET entered = TRUE, check_in_time = NOW() WHERE ... AND entered = FALSE RETURNING id`) para impedir dupla entrada concorrente na portaria.
2. **Dinheiro em centavos:** nunca usar `float` para cálculos financeiros; `ticket_price_cents` e `purchase_price_cents` são `int64` (`BIGINT`).
3. **Webhooks fail-closed:** `VerifyWebhookAuth` rejeita qualquer chamada se `ABACATE_WEBHOOK_SECRET` estiver vazio e valida segredo/HMAC em tempo constante antes de consultar o status na API do provedor.
4. **Media service stateless:** `services/media` nunca deve importar drivers de banco nem acessar Postgres/S3 diretamente; ele apenas recebe JSON/bytes do `api` e devolve `image/png` ou `application/pdf`.
5. **Allowlists e sanitização:** validar fontes contra `config.AllowedInviteFonts`, restringir `/persistent/` exclusivamente a imagens em `party_logos/` e sanitizar células CSV com `SanitizeCSVCell`.
6. **Pix ↔ referência do pagamento:** gere o `qr_hash` do convidado **antes** de criar a cobrança e persista exatamente o mesmo valor. Em compras de um ingresso, o `external_reference` do Mercado Pago é `guest.qr_hash`; em pedidos multi-ingresso (`ticket_order`), é `ticket_order.public_token`. Divergências devem ser `GatewayError` (400), nunca 502.
7. **Logos:** uploads retornam `/persistent/party_logos/<arquivo>` (nunca URL pré-assinada + query de cache-bust, que quebra a assinatura). O limite é 10 MB na API; o proxy reverso precisa de `client_max_body_size` ≥ 12 MB.
8. **Mapas:** use o filtro Pongo2 `{{ local|maps_url }}` (não existe `generate_google_maps_url`); local vazio não deve renderizar link.
9. **Confirmação de pagamento:** webhook e polling (`/payment/check_status/<token>` e `/payment/check_order_status/<token>`) compartilham `checkProviderStatus` + `applyStatusTransition`; os dois devem confirmar o pagamento mesmo se um falhar. Em pedidos, use `applyOrderStatusTransition`, que é idempotente.
10. **Limite de convidados:** toda criação de convidado/ingresso deve passar por uma variante `*WithCapacity` do repositório (lock da linha `party` + contagem). A contagem ignora `failed`/`refunded` e ignora Pix `pending` já expirado. Nunca insira convidado direto se `party.max_guests` pode estar definido.
11. **Pausa de vendas:** `party.sales_paused` + `sales_paused_until` bloqueiam apenas a compra pública (`handleBuyTicketPublic`); links de convite do dono continuam ativos. A pausa é ação exclusiva do dono.
12. **Identidade:** `user.first_name`/`last_name` são o nome público (`DisplayName()`); `username` é legado e pode ser nulo. Não use `username` em telas novas e mantenha o fallback nas queries de exibição.

---

## 5. Comandos de Lint, Testes e Execução Local

### Backend Go (`services/api`)
```bash
cd services/api
go vet ./...
go test -race ./...
# Integração com PostgreSQL (repositório + handlers). Use um banco descartável.
TEST_DATABASE_URL="postgresql://postgres:senha@127.0.0.1:5432/attendance_test" \
  go test -race -p 1 ./...
# Cobertura (piso de 30% no CI):
TEST_DATABASE_URL=... go test -p 1 -coverprofile=coverage.out ./... && go tool cover -func=coverage.out | tail -1
# Se golangci-lint estiver instalado:
golangci-lint run --config=../../.golangci.yml
```

> Testes de integração usam `TEST_DATABASE_URL` e fazem `DROP SCHEMA public`;
> **nunca** aponte para o banco de produção. Rode com `-p 1` para evitar que
> pacotes reiniciem o schema em paralelo.

### Media Service Python (`services/media`)
```bash
cd services/media
uv run --python 3.12 --with-requirements requirements.txt --with ruff --with pytest --with httpx \
  sh -c "ruff check . && pytest -v"
```

### Suíte de Paridade & Segurança Black-Box
```bash
BASE_URL=http://127.0.0.1:5050 uv run --with pytest --with httpx \
  pytest tests/parity/test_parity_and_security.py -v
```

### Subir a stack completa no Docker (com Cloudflare Tunnel `dev-qrpass`)
```bash
# Garanta que o túnel cloudflared está ativo no host
systemctl status cloudflared.service

# Suba a stack na porta 5050 (apontada pelo túnel dev-qrpass)
APP_PORT=5050 docker compose --env-file .env -p attendancemanager up -d --build --wait
```

> **Domínio de desenvolvimento:** para testar no navegador (incluindo **Cloudflare Turnstile**, **Google OAuth**, **Mercado Pago OAuth** e **webhooks Pix**), acesse sempre via **`https://dev-qrpass.muriloscolari.me`** (exposto pelo `cloudflared.service` apontando para `127.0.0.1:5050`, com `PUBLIC_BASE_URL=https://dev-qrpass.muriloscolari.me` no `.env`), e não por `http://127.0.0.1:5050` onde o Turnstile retorna erro de domínio (`110200`).

> No CI, `go test` roda com Go **1.27** e `govulncheck` (0 vulnerabilidades
> alcançáveis). A cobertura total tem piso de **30%**; a suíte de paridade sobe
> o compose e roda os 15 testes black-box.

---

## 6. Deploy e Produção

- **Produção:** o servidor `ssh oracle-arm` (Oracle ARM, `VM.Standard.A1.Flex`)
  é a produção real desde 2026-12. O projeto fica em `~/docker/qrpass`, compose
  project `qrpass`, porta `5757`. Qualquer alteração feita ali afeta usuários
  reais; faça backup antes de cutovers.
- **Fallback:** `ssh oracle` (x86) teve o stack `qrpass` parado no cutover; a VM
  segue ligada com os volumes `qrpass_postgres_data` e `qrpass_qrpass_storage`
  preservados. Não religue sem antes tirar o `qrpass.muriloscolari.me` do DNS.
- Push na `main` publica `ghcr.io/muriloscolari/attendancemanager-api` e
  `ghcr.io/muriloscolari/attendancemanager-media` em **multi-arch**
  (`linux/amd64` + `linux/arm64`).
- Servidor: `ssh oracle-arm` (Ubuntu/Oracle), projeto em `~/docker/qrpass`,
  compose project `qrpass`, porta `5757`.
- Atualização:

  ```bash
  ssh oracle-arm
  cd ~/docker/qrpass
  git pull --ff-only origin main
  docker compose -p qrpass pull
  docker compose -p qrpass up -d --remove-orphans --wait
  ```

- Saúde: `GET /healthz` (processo) e `GET /readyz` (banco + media).
- Banco: migrations rodam sozinhas no startup do `api`; faça backup antes de
  cutovers (`docs/MIGRATION.md`). Backups da VM em `~/backups`.
- Nginx da VM: `client_max_body_size 12m` (ver `docs/nginx.conf.example`);
  sem isso uploads de logo retornam 413 antes de chegar na API.
- Imagens/objetos: Backblaze B2; `payment_qrcodes/` é apagado após pagamento
  confirmado. O volume `qrpass_qrpass_storage` é apenas fallback.
