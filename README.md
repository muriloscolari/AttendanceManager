# Entriq (AttendanceManager)

SaaS de gestão de eventos: convites com QR Code único, venda de ingressos via Pix, página pública do evento e controle de portaria por scanner web em tempo real.

## Arquitetura

O backend é uma arquitetura de dois serviços:

| Serviço | Stack | Responsabilidade |
| --- | --- | --- |
| `services/api` | Go + chi + pgx + pongo2 | Regras de negócio, autenticação JWT, SSR, banco PostgreSQL, check-in atômico, storage S3/B2, pagamentos (Mercado Pago/AbacatePay) e webhooks |
| `services/media` | Python 3.12 + FastAPI | Renderização stateless de convites PNG (Pillow + qrcode) e relatórios PDF (fpdf2 + matplotlib) |

O `media` não acessa banco nem storage e não expõe porta no host; a `api` o alcança pela rede interna do Docker com `X-Internal-Token`.

```text
services/
├── api/
│   ├── cmd/api/            # entrypoint, config, migrations, graceful shutdown
│   ├── internal/           # auth, handlers, repository, payment, security, storage, web
│   ├── migrations/         # SQL idempotente
│   └── web/                # templates pongo2 + estáticos embutidos via embed.FS
└── media/
    ├── app/                # FastAPI: /healthz, /render/invite, /render/pdf
    ├── fonts/              # fontes permitidas para convites
    └── tests/
tests/parity/               # suíte black-box de paridade e segurança (HTTP)
```

## Funcionalidades

- Gestão de eventos, colaboradores e convidados.
- Convite com QR Code único e página pública compartilhável.
- Check-in atômico por scanner web (sem dupla entrada), com feedback visual e sonoro.
- Venda de ingressos via Pix (Mercado Pago principal, AbacatePay compatível), com webhooks validados e proteção anti-IDOR.
- Estatísticas em tempo real e exportação CSV/PDF.
- Convites personalizados com fontes e logo do evento.
- Tema claro/escuro e exportação do convite em PNG.

## Requisitos

- Docker + Docker Compose (recomendado), ou:
- Go 1.25+, Python 3.12+, PostgreSQL 15+ para desenvolvimento local.

## Subir com Docker

1. Crie o `.env` a partir do exemplo:

   ```bash
   cp .env.example .env
   ```

2. Preencha os obrigatórios:

   ```bash
   # chave de sessão/CSRF/JWT
   openssl rand -hex 32
   # token interno api <-> media
   openssl rand -hex 32
   # chave Fernet para tokens OAuth
   python -c "from cryptography.fernet import Fernet; print(Fernet.generate_key().decode())"
   ```

   Defina `SECRET_KEY`, `MEDIA_INTERNAL_TOKEN`, `TOKEN_ENCRYPTION_KEY` e `POSTGRES_PASSWORD`.

3. Suba a stack:

   ```bash
   APP_PORT=5757 docker compose up -d --build --wait
   ```

4. Acesse `http://localhost:5757`. Saúde: `GET /healthz` (processo) e `GET /readyz` (banco + media).

> A `api` valida a configuração no startup e não sobe com `SECRET_KEY` ausente/curta, `MEDIA_INTERNAL_TOKEN` vazio, `TOKEN_ENCRYPTION_KEY` inválida ou credenciais de pagamento parcialmente configuradas.

## Variáveis de ambiente

Todas estão documentadas em [`.env.example`](.env.example). As principais:

| Variável | Obrigatória | Descrição |
| --- | --- | --- |
| `SECRET_KEY` | sim | Assina JWT e CSRF; mínimo 32 caracteres |
| `MEDIA_INTERNAL_TOKEN` | sim | Autenticação interna entre `api` e `media` |
| `TOKEN_ENCRYPTION_KEY` | sim | Chave Fernet para cifrar tokens OAuth |
| `DATABASE_URL` / `POSTGRES_*` | sim | Conexão PostgreSQL |
| `SESSION_COOKIE_SECURE` | recomendado | `true` em produção HTTPS |
| `PAYMENT_PROVIDER` | não | `mercadopago` (padrão) ou `abacatepay` |
| `MERCADOPAGO_*` | condicional | Exigidas em conjunto quando o MP é configurado |
| `B2_*` | não | Storage S3/B2; fallback para disco local |

## Desenvolvimento local

```bash
# API
cd services/api
go run ./cmd/api

# Media
cd services/media
uv run --python 3.12 --with-requirements requirements.txt uvicorn app.main:app --port 8000
```

A API precisa de um PostgreSQL acessível (`DATABASE_URL`) e aplica as migrations automaticamente no startup.

## Testes e lint

```bash
# Go
cd services/api
go vet ./...
go test -race ./...
# Integração (usa um banco descartável; recria o schema)
TEST_DATABASE_URL="postgresql://postgres:senha@127.0.0.1:5432/attendance_test" \
  go test -race -p 1 ./...
golangci-lint run --config=../../.golangci.yml

# Media
cd services/media
uv run --python 3.12 --with-requirements requirements.txt --with ruff --with pytest --with httpx \
  sh -c "ruff check . && pytest -v"

# Paridade e segurança (stack rodando)
BASE_URL=http://127.0.0.1:5757 uv run --with pytest --with httpx \
  pytest tests/parity -v
```

> Para rodar a paridade contra HTTP local, use `SESSION_COOKIE_SECURE=false`.

## Deploy e migração

- Publicação: push na `main` publica `ghcr.io/muriloscolari/attendancemanager-api` e `ghcr.io/muriloscolari/attendancemanager-media`.
- Produção: `docker compose pull && docker compose up -d`.
- Migração do backend Flask: veja [`docs/MIGRATION.md`](docs/MIGRATION.md).
- Operação (backup, rollback, saúde): veja [`docs/OPERATIONS.md`](docs/OPERATIONS.md).

## Licença

Uso proprietário — consulte `LICENSE`.
