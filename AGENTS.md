# AGENTS.md — Guia de Arquitetura e Convenções do QRPass (AttendanceManager)

Este documento orienta agentes de IA e desenvolvedores que trabalham no repositório **QRPass (`AttendanceManager`)**. Siga estas convenções, invariantes de segurança e fluxos de verificação em qualquer alteração.

---

## 1. Visão Geral e Stack

O **QRPass** é uma aplicação web SaaS para gerenciamento de eventos, emissão de convites com QR Code único, venda de ingressos via **Pix** e controle de portaria via scanner web em tempo real.

- **Linguagem / Framework:** Python 3.10+, Flask 3 (`create_app` factory em `app/__init__.py`)
- **Banco de Dados / ORM:** PostgreSQL 15+ (produção/Docker), SQLAlchemy + Flask-Migrate (Alembic)
- **Autenticação & Segurança:** Flask-Login (`session_protection = 'strong'`), Flask-WTF (`CSRFProtect` global), `cryptography` (`Fernet`) para segredos em repouso, `ProxyFix` atrás de Cloudflare/reverse proxy
- **Pagamentos:** Multi-gateway com **Mercado Pago** como principal (Pix via Checkout Transparente `/v1/payments` + OAuth 2.0 / PKCE S256 para recebimento direto na conta do organizador) e **AbacatePay v2** preservado para compatibilidade/fallback
- **Armazenamento:** Backblaze B2 (compatível com S3 via `boto3`) com fallback/cache em disco local (`STORAGE_BASE_PATH`)
- **Frontend:** Templates Jinja2, Tailwind CSS (`app/static/js/tailwind-3.4.16.js`), design system próprio (`app/static/css/{tokens,base,hallmark}.css`), `html5-qrcode`, `Chart.js`
- **Exportação & Convites:** Pillow + `qrcode` (convites PNG), `fpdf2` + `matplotlib` (relatórios PDF), CSV com sanitização anti-CSV-injection
- **Deploy:** Docker + Gunicorn (`Dockerfile`, `docker-compose.yml`), imagem publicada automaticamente pelo GitHub Actions em `ghcr.io/muriloscolari/attendancemanager:latest` ao fazer push na `main`

---

## 2. Estrutura do Repositório

```text
app/
├── __init__.py                  # App factory, extensões, ProxyFix, security headers + CSP
├── config.py                    # Configurações via variáveis de ambiente (Config)
├── extensions.py                # Instâncias db, login_manager, migrate, csrf
├── models.py                    # User, MercadoPagoAccount, Party, Guest, party_collaborators
├── utils.py                     # Geração de QR/convites, PDF, stats, sanitização CSV, helpers Pix
├── services/
│   ├── crypto.py                # Criptografia autenticada Fernet (TOKEN_ENCRYPTION_KEY, fail-closed)
│   ├── storage.py               # Serviço S3/Backblaze B2 + cache/compressão de imagens
│   └── payments/
│       ├── __init__.py          # Exports públicos da camada de pagamentos
│       ├── base.py              # PaymentGateway (ABC), dataclasses, exceções, validação CPF/CNPJ
│       ├── factory.py           # get_active_provider_name() e get_payment_gateway()
│       ├── mercadopago.py       # MercadoPagoOAuthService, MercadoPagoGateway, verify_webhook
│       └── abacatepay.py        # AbacatePayGateway (v2 transparents)
├── views/
│   ├── __init__.py              # check_collaboration_permission(), safe_redirect_target()
│   ├── auth.py                  # /auth/login, /auth/signup, /auth/logout
│   ├── main.py                  # /, /about, /dashboard, /my_invitations, /complete_profile, /persistent/*
│   ├── party.py                 # CRUD de festas, colaboradores, convidados, scanner/check-in, CSV/PDF
│   ├── payment.py               # OAuth MP (/integrations/mercadopago/*), checkout Pix, polling, webhooks
│   └── public.py                # Página pública (/p/<id>) e scanner web (/scanner)
├── templates/                   # Templates Jinja2 (layout.html + páginas)
└── static/                      # CSS (tokens, base, hallmark), JS, fontes e assets
migrations/versions/             # Migrações Alembic (sempre manter linear e reversível)
tests/                           # Suíte pytest (test_mercadopago_payments.py, etc.)
```

---

## 3. Modelos de Dados Principais (`app/models.py`)

- **`User`**: organizadores e compradores. Possui `tax_id` (CPF/CNPJ único), `cellphone`, `parties`, `collaborations` e propriedade `has_active_mercadopago`.
- **`MercadoPagoAccount`** (1:1 com `User`): guarda `mp_user_id` (único), `mp_email`, `mp_nickname`, `access_token_encrypted`, `refresh_token_encrypted`, `scope` (`db.Text`), `token_expires_at`, `live_mode`, `is_active`.
- **`Party`**: evento com `party_code` (acesso do scanner), `share_code` (convite de colaboradores), `shareable_link_id` (URL pública), `ticket_price`, `allow_public_purchase`, `invite_font`, `logo_filename`.
- **`Guest`**: ingresso/convidado com `qr_hash` (único, conteúdo do QR Code), `entered`, `check_in_time`, `payment_status` (`not_applicable`, `pending`, `pending_owner_invite`, `paid`, `failed`, `refunded`), `payment_provider` (`mercadopago`, `abacatepay`, `free`), `payment_charge_id`, `payment_token` (token CSPRNG público anti-IDOR), `pix_expires_at`, `payment_ticket_url`, `payment_idempotency_key`.

---

## 4. Arquitetura de Pagamentos e Fluxos Críticos

### 4.1 Multi-Gateway (`app/services/payments/`)
- O gateway principal é selecionado por `PAYMENT_PROVIDER` (padrão `mercadopago`) via `get_payment_gateway()`.
- Cada registro `Guest` guarda `payment_provider`, permitindo convivência entre cobranças antigas (`abacatepay`) e novas (`mercadopago`) na mesma base.
- Novas integrações ou ajustes de API do Mercado Pago devem ficar encapsulados em `app/services/payments/mercadopago.py` sem vazar lógica de HTTP para views ou templates.

### 4.2 Mercado Pago (Pix + OAuth 2.0 / PKCE / Marketplace)
- **Endpoint de cobrança:** `POST https://api.mercadopago.com/v1/payments` autenticado com o `access_token` OAuth do **dono da festa** (`party.owner.mp_account`), `payment_method_id: "pix"` e `X-Idempotency-Key` único por tentativa.
- **Comissão opcional da plataforma:** `MERCADOPAGO_PLATFORM_FEE_PERCENT` (padrão `0.0`); se `> 0`, envia `application_fee` no payload.
- **Convite direto do dono (`buy_ticket_owner_invite`):** usa geração sob demanda (*Lazy Pix*) — `register_guest_for_payment` cria apenas o link e a cobrança Pix só é gerada quando o convidado abre o link e informa e-mail + CPF/CNPJ (evita expiração prematura e erro de autopagamento).
- **Contas de teste (Sandbox):** contas `TESTUSER` não possuem chave Pix registrada no Banco Central e retornam `user_allowed_only_in_test` no endpoint Pix. Testes reais de Pix exigem conta Mercado Pago real conectada e pagador com e-mail/conta diferente da conta recebedora.

---

## 5. Regras de Segurança Obrigatórias (Não Quebrar)

1. **Proteção anti-IDOR nos pagamentos (`payment_token`):**
   - IDs do Mercado Pago são inteiros sequenciais. **Nunca** aceite `payment_charge_id` do Mercado Pago nas rotas públicas `/show_ticket_payment/<token>` ou `/payment/check_status/<token>`.
   - Use sempre `Guest.payment_token` (gerado com `secrets.token_urlsafe`). Fallback por `payment_charge_id` só é permitido quando `payment_provider == 'abacatepay'`.
2. **Criptografia de tokens OAuth em repouso:**
   - `access_token` e `refresh_token` devem sempre passar por `encrypt_secret` / `decrypt_secret` (`app/services/crypto.py`).
   - Comportamento *fail-closed*: se `TOKEN_ENCRYPTION_KEY` estiver ausente/inválida, a operação deve falhar. Nunca logar tokens em texto claro.
3. **OAuth 2.0 + PKCE:**
   - `state` (CSPRNG) validado com `hmac.compare_digest`, vinculado a `current_user.id`, TTL de 10 minutos, consumo único (`session.pop('mp_oauth', None)`) e `code_challenge_method=S256`.
   - Sempre verificar unicidade de `mp_user_id` para impedir que uma mesma conta Mercado Pago seja vinculada a dois usuários distintos do QRPass.
   - Renovação (`refresh_token`) deve usar lock pessimista `with_for_update()` na linha `MercadoPagoAccount` e persistir o novo `refresh_token` rotacionado.
4. **Webhooks (`POST /webhooks/mercadopago` e `/webhooks/abacatepay`):**
   - Validação de assinatura HMAC **fail-closed** (`x-signature` com janela anti-replay `ts` no Mercado Pago; segredo/HMAC no AbacatePay).
   - **Nunca** confiar apenas no corpo do webhook: sempre consultar `GET /v1/payments/{id}` na API do provedor e validar todas as invariantes (`status == 'approved'`, `payment_method_id == 'pix'`, `currency_id == 'BRL'`, `transaction_amount >= expected`, `external_reference == guest.qr_hash`, `collector_id == owner.mp_user_id`, `live_mode`).
   - Usar `with_for_update()` ao transitar `Guest.payment_status`.
   - Eventos `refunded` / `charged_back` devem marcar `payment_status = 'refunded'` (bloqueando automaticamente o ingresso no scanner).
5. **Check-in e Portaria (`app/views/party.py`):**
   - `mark_entered` e `toggle_entry_manually` devem permitir entrada quando `payment_status in ('paid', 'not_applicable')`, mesmo quando `party.ticket_price > 0` (convidados gratuitos/cortesia têm `payment_status = 'not_applicable'`).
   - `mark_entered` exige dono/colaborador autenticado ou cookie `party_code` válido comparado com `secrets.compare_digest`.
6. **CSP, CSRF e Redirects:**
   - Manter headers de segurança e CSP em `app/__init__.py`.
   - Todo redirect com alvo vindo de query/form (`next`) deve passar por `safe_redirect_target()`.
   - Todas as rotas `POST/PUT/DELETE` não-webhook são protegidas por CSRF (`layout.html` injeta `X-CSRFToken` automaticamente no `window.fetch`).

---

## 6. Banco de Dados e Migrações

- Nunca altere tabelas em produção manualmente; toda mudança em `app/models.py` exige uma migração em `migrations/versions/`.
- Atenção às diferenças SQLite vs. PostgreSQL: PostgreSQL enforça tamanho de `VARCHAR(n)` (ex.: `MercadoPagoAccount.scope` deve permanecer `db.Text`).
- Valide sempre o ciclo de migração antes de commitar:
  ```bash
  STORAGE_BASE_PATH=/tmp/test_storage DATABASE_URL="sqlite:////tmp/test_mig.db" FLASK_APP=run.py ./venv/bin/flask db upgrade
  ```

---

## 7. Como Trabalhar, Testar e Implantar

1. **Ambiente virtual e testes locais:**
   ```bash
   ./venv/bin/python -m pytest -v
   ```
   - Ao alterar fluxos de pagamento, OAuth, webhooks, check-in ou permissões, adicione/atualize testes em `tests/` usando mocks para chamadas HTTP externas (nunca dependa de rede externa nos testes unitários).
2. **Branches e Git:**
   - Para novas features ou mudanças estruturais, trabalhe em uma branch dedicada (ex.: `feat/...` ou `fix/...`) antes de fazer merge na `main`.
   - **Nunca** commite `.env`, arquivos de banco local (`instance/*.db`), chaves privadas ou overrides específicos de máquina (`docker-compose.override.yml`).
3. **Desenvolvimento local com Docker:**
   - `docker-compose.yml` aponta para a imagem oficial do `ghcr.io`. Para testar mudanças localmente em container sem alterar `docker-compose.yml`, use um `docker-compose.override.yml` local (não rastreado no Git) com `build: .`.
   - Mudanças em `app/templates/`, `app/views/` ou `app/services/` exigem rebuild/restart do container `web` para refletir no ambiente Docker.
4. **Produção:**
   - Push na `main` dispara o workflow do GitHub Actions que publica `ghcr.io/muriloscolari/attendancemanager:latest`.
   - No servidor de produção, o container executa `flask db upgrade && gunicorn ...` automaticamente na inicialização (`Dockerfile`).
