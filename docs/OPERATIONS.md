# Operação

## Saúde

- `GET /healthz` — o processo HTTP está de pé (`{"status":"ok"}`).
- `GET /readyz` — banco e media service acessíveis; retorna `503` com o detalhe
  por componente quando algo falha.

O `docker compose` usa `/readyz` no healthcheck da API e `/healthz` no do media.

## Logs

A API escreve logs estruturados em JSON no stdout (`slog`), incluindo
`err` e contexto. O media usa o log padrão do Uvicorn.

```bash
docker compose logs -f api
docker compose logs -f media
```

Nunca logue tokens OAuth, `payment_token` ou chaves.

## Backup

Banco:

```bash
docker exec attendancemanager-db-1 \
  pg_dump -U "$POSTGRES_USER" -Fc "$POSTGRES_DB" > backup-$(date +%F).dump
```

Arquivos (logos/QR codes):

```bash
docker run --rm -v attendancemanager_qrpass_storage:/data -v "$PWD":/backup \
  alpine tar czf /backup/qrpass_storage-$(date +%F).tar.gz -C /data .
```

Automatize com cron no host e teste a restauração periodicamente.

## Restauração

```bash
docker compose up -d db
docker exec -i attendancemanager-db-1 \
  pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --clean --if-exists < backup.dump
docker compose up -d
```

## Proxy reverso (nginx)

A API aceita uploads de até **10 MB** (logos). O nginx precisa de um limite
igual ou maior; o padrão de 1 MB retorna **413 Request Entity Too Large** antes
da requisição chegar na API.

```nginx
server {
    server_name qrpass.example.com;
    client_max_body_size 12m;

    location / {
        proxy_pass http://127.0.0.1:5757;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

Exemplo completo em [`docs/nginx.conf.example`](nginx.conf.example). Depois de
alterar: `sudo nginx -t && sudo systemctl reload nginx`.

## Deploy e rollback de versão

- Push na `main` publica `attendancemanager-api` e `attendancemanager-media`
  (tags `latest` e SHA).
- Produção:

  ```bash
  docker compose pull
  docker compose up -d --wait
  ```

- Rollback para um SHA específico:

  ```bash
  IMAGE_TAG=<sha> docker compose pull
  IMAGE_TAG=<sha> docker compose up -d --wait
  ```

## Rotação de segredos

| Segredo | Efeito |
| --- | --- |
| `SECRET_KEY` | Invalida sessões/JWT ativos; usuários precisam logar de novo |
| `MEDIA_INTERNAL_TOKEN` | Troque na API e no media juntos; reinicie ambos |
| `TOKEN_ENCRYPTION_KEY` | **Não** troque sem re-cifrar os tokens OAuth existentes |

## Limites conhecidos

- Rate limiting é em memória: com mais de uma réplica, cada instância tem seu
  próprio contador. Para escala horizontal, evolua para Redis/DB.
- `TRUST_PROXY_COUNT` deve refletir quantos proxies confiáveis existem à frente
  da API. Com `0`, o header `X-Forwarded-For` é ignorado (evita spoofing).
- Refresh tokens são rotativos e revogáveis: cada uso invalida o anterior. Reuso
  de um token já rotacionado encerra todas as sessões do usuário.
- O media roda com 2 workers; o dimensionamento é por CPU/memória do container.
- O access token (cookie) tem TTL de 24h; o refresh token (30d) é rotativo e
  revogável no banco (`refresh_session`). O logout revoga o refresh atual.

## Entrega de ingressos por e-mail (Guest Checkout)

A compra pública permite checkout sem conta. Quando configurada a entrega por
e-mail, a API envia automaticamente a confirmação do pedido com o link direto
(`/show_ticket_order/<token>`) e até 10 convites PNG anexados:

- `EMAIL_PROVIDER`: `resend` (recomendado via HTTPS, sem bloqueio de porta na
  Oracle), `smtp` ou vazio (desabilitado).
- `EMAIL_FROM`: remetente exibido (ex.: `Entriq <ingressos@entriq.me>`).
- `PUBLIC_BASE_URL`: URL pública base (ex.: `https://qrpass.muriloscolari.me`)
  usada nos links de e-mails disparados em segundo plano por webhooks.
- Para `resend`: `RESEND_API_KEY`.
- Para `smtp`: `SMTP_HOST`, `SMTP_PORT` (padrão `587`), `SMTP_USER`, `SMTP_PASS`.
