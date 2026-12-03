"""Add Mercado Pago OAuth account and multi-gateway payment fields

Revision ID: 7b3c9e2a1f4d
Revises: 091bc7ece679
Create Date: 2026-12-03 05:12:30.000000

"""
import secrets
from alembic import op
import sqlalchemy as sa


# revision identifiers, used by Alembic.
revision = '7b3c9e2a1f4d'
down_revision = '091bc7ece679'
branch_labels = None
depends_on = None


def upgrade():
    op.create_table(
        'mercado_pago_account',
        sa.Column('id', sa.Integer(), nullable=False),
        sa.Column('user_id', sa.Integer(), nullable=False),
        sa.Column('mp_user_id', sa.String(length=64), nullable=False),
        sa.Column('mp_email', sa.String(length=120), nullable=True),
        sa.Column('mp_nickname', sa.String(length=120), nullable=True),
        sa.Column('public_key', sa.String(length=255), nullable=True),
        sa.Column('access_token_encrypted', sa.Text(), nullable=False),
        sa.Column('refresh_token_encrypted', sa.Text(), nullable=False),
        sa.Column('scope', sa.String(length=255), nullable=True),
        sa.Column('live_mode', sa.Boolean(), nullable=False, server_default=sa.true()),
        sa.Column('token_expires_at', sa.DateTime(timezone=True), nullable=False),
        sa.Column('is_active', sa.Boolean(), nullable=False, server_default=sa.true()),
        sa.Column('connected_at', sa.DateTime(timezone=True), nullable=False),
        sa.Column('updated_at', sa.DateTime(timezone=True), nullable=False),
        sa.ForeignKeyConstraint(['user_id'], ['user.id'], ondelete='CASCADE'),
        sa.PrimaryKeyConstraint('id'),
        sa.UniqueConstraint('user_id'),
        sa.UniqueConstraint('mp_user_id'),
    )
    op.create_index(op.f('ix_mercado_pago_account_mp_user_id'), 'mercado_pago_account', ['mp_user_id'], unique=True)

    with op.batch_alter_table('guest', schema=None) as batch_op:
        batch_op.add_column(sa.Column('payment_provider', sa.String(length=30), nullable=False, server_default='abacatepay'))
        batch_op.add_column(sa.Column('payment_token', sa.String(length=64), nullable=True))
        batch_op.add_column(sa.Column('pix_expires_at', sa.DateTime(timezone=True), nullable=True))
        batch_op.add_column(sa.Column('payment_ticket_url', sa.String(length=512), nullable=True))
        batch_op.add_column(sa.Column('payment_idempotency_key', sa.String(length=64), nullable=True))
        batch_op.create_index(op.f('ix_guest_payment_token'), ['payment_token'], unique=True)

    # Preenche payment_token aleatório para cobranças legadas existentes
    conn = op.get_bind()
    rows = conn.execute(sa.text("SELECT id FROM guest WHERE payment_charge_id IS NOT NULL AND payment_token IS NULL")).fetchall()
    for (guest_id,) in rows:
        conn.execute(
            sa.text("UPDATE guest SET payment_token = :token WHERE id = :id"),
            {"token": secrets.token_urlsafe(24), "id": guest_id},
        )


def downgrade():
    with op.batch_alter_table('guest', schema=None) as batch_op:
        batch_op.drop_index(op.f('ix_guest_payment_token'))
        batch_op.drop_column('payment_idempotency_key')
        batch_op.drop_column('payment_ticket_url')
        batch_op.drop_column('pix_expires_at')
        batch_op.drop_column('payment_token')
        batch_op.drop_column('payment_provider')

    op.drop_index(op.f('ix_mercado_pago_account_mp_user_id'), table_name='mercado_pago_account')
    op.drop_table('mercado_pago_account')
