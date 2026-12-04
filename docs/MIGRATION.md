# Migração do backend Flask para Go

Este documento descreve o cutover de uma instalação Flask (`app/`) para a stack
Go (`services/api` + `services/media`).

## Pré-requisitos

1. **Backup do banco** (obrigatório):

   ```bash
   docker exec attendancemanager-db-1 \
     pg_dump -U "$POSTGRES_USER" -Fc "$POSTGRES_DB" > backup-$(date +%F).dump
   ```

2. **Backup do volume de arquivos** (logos e QR codes):

   ```bash
   docker run --rm -v attendancemanager_qrpass_storage:/data -v "$PWD":/backup \
     alpine tar czf /backup/qrpass_storage-$(date +%F).tar.gz -C /data .
   ```

3. **Mantenha `TOKEN_ENCRYPTION_KEY` e `SECRET_KEY` iguais** aos usados pelo
   Flask. Os tokens OAuth do Mercado Pago já gravados no banco foram cifrados
   com essa chave Fernet e precisam continuar legíveis.

4. Anote a tag da imagem Flask em uso para rollback.

## Passos

1. Atualize o código e o `.env`:

   ```bash
   git pull
   cp .env.example .env   # se ainda não existir, e preencha os valores
   ```

   Variáveis novas obrigatórias: `MEDIA_INTERNAL_TOKEN`, `TOKEN_ENCRYPTION_KEY`
   (já existia no Flask) e as `MERCADOPAGO_*`.

2. Pare a stack antiga:

   ```bash
   docker compose down
   ```

   Não use `-v`: os volumes `postgres_data` e `qrpass_storage` são preservados.

3. Suba a stack Go:

   ```bash
   APP_PORT=5757 docker compose up -d --build --wait
   ```

   Na inicialização a API aplica, em ordem, `services/api/migrations/001_initial.sql`
   a `004_ticket_orders.sql`. Todas são idempotentes: criam o que falta, adicionam
   colunas, fazem o backfill de valores em reais e criam o modelo de pedidos
   multi-ingresso.

4. Verifique:

   ```bash
   curl -fsS http://localhost:5757/healthz
   curl -fsS http://localhost:5757/readyz
   docker compose logs --tail=100 api
   ```

5. Faça um smoke test: login com usuário existente, abrir uma festa, gerar um
   convite, abrir a página pública e simular um check-in.

## Observações de schema

- A tabela `alembic_version` do Flask permanece no banco. Ela é ignorada pela
  API Go e pode ser removida depois do cutover, se desejado.
- A migração Go não altera tipos de colunas existentes. O schema do Flask já é
  compatível com os modelos Go; o teste de ensaio com o dump real é recomendado.
- Valores monetários passam a ser lidos de `*_cents` (`BIGINT`). O backfill roda
  uma única vez, quando a coluna ainda está zerada.

## Rollback

1. Pare a stack Go: `docker compose down`.
2. Restaure o banco:

   ```bash
   docker compose up -d db
   docker exec -i attendancemanager-db-1 \
     pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --clean --if-exists < backup-AAAA-MM-DD.dump
   ```

3. Restaure o volume de arquivos, se necessário.
4. Suba a imagem Flask anterior (tag antiga no GHCR) com o `docker-compose.yml`
   correspondente e valide `/`.
