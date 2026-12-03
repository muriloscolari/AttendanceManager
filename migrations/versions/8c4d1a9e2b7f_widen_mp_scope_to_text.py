"""Widen mercado_pago_account.scope from VARCHAR(255) to TEXT

Revision ID: 8c4d1a9e2b7f
Revises: 7b3c9e2a1f4d
Create Date: 2026-12-03 18:48:30.000000

"""
from alembic import op
import sqlalchemy as sa


# revision identifiers, used by Alembic.
revision = '8c4d1a9e2b7f'
down_revision = '7b3c9e2a1f4d'
branch_labels = None
depends_on = None


def upgrade():
    with op.batch_alter_table('mercado_pago_account', schema=None) as batch_op:
        batch_op.alter_column(
            'scope',
            existing_type=sa.String(length=255),
            type_=sa.Text(),
            existing_nullable=True,
        )


def downgrade():
    with op.batch_alter_table('mercado_pago_account', schema=None) as batch_op:
        batch_op.alter_column(
            'scope',
            existing_type=sa.Text(),
            type_=sa.String(length=255),
            existing_nullable=True,
        )
