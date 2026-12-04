from datetime import datetime
from flask import url_for
from flask_login import UserMixin
from werkzeug.security import generate_password_hash, check_password_hash
from app.extensions import db, login_manager
from app.config import Config

party_collaborators = db.Table('party_collaborators',
    db.Column('user_id', db.Integer, db.ForeignKey('user.id'), primary_key=True),
    db.Column('party_id', db.Integer, db.ForeignKey('party.id'), primary_key=True)
)

class User(UserMixin, db.Model):
    id = db.Column(db.Integer, primary_key=True)
    username = db.Column(db.String(80), unique=True, nullable=False)
    password_hash = db.Column(db.String(200), nullable=False)
    email = db.Column(db.String(120), unique=True, nullable=False)
    tax_id = db.Column(db.String(20), unique=True, nullable=True)
    cellphone = db.Column(db.String(20), nullable=True)
    parties = db.relationship('Party', backref='owner', lazy=True, cascade="all, delete-orphan")
    collaborations = db.relationship('Party', secondary=party_collaborators, lazy='subquery',
                                     backref=db.backref('collaborators', lazy=True))
    def set_password(self, password):
        self.password_hash = generate_password_hash(password)
    def check_password(self, password):
        return check_password_hash(self.password_hash, password)

    @property
    def has_active_mercadopago(self):
        return bool(self.mp_account and self.mp_account.is_active)


class MercadoPagoAccount(db.Model):
    """Armazena as credenciais OAuth (criptografadas) da conta Mercado Pago do organizador."""
    __tablename__ = 'mercado_pago_account'
    id = db.Column(db.Integer, primary_key=True)
    user_id = db.Column(db.Integer, db.ForeignKey('user.id', ondelete='CASCADE'), unique=True, nullable=False)
    mp_user_id = db.Column(db.String(64), unique=True, nullable=False, index=True)
    mp_email = db.Column(db.String(120), nullable=True)
    mp_nickname = db.Column(db.String(120), nullable=True)
    public_key = db.Column(db.String(255), nullable=True)
    access_token_encrypted = db.Column(db.Text, nullable=False)
    refresh_token_encrypted = db.Column(db.Text, nullable=False)
    scope = db.Column(db.Text, nullable=True)
    live_mode = db.Column(db.Boolean, default=True, nullable=False)
    token_expires_at = db.Column(db.DateTime(timezone=True), nullable=False)
    is_active = db.Column(db.Boolean, default=True, nullable=False)
    connected_at = db.Column(db.DateTime(timezone=True), default=lambda: datetime.now(Config.BRASILIA_TZ), nullable=False)
    updated_at = db.Column(
        db.DateTime(timezone=True),
        default=lambda: datetime.now(Config.BRASILIA_TZ),
        onupdate=lambda: datetime.now(Config.BRASILIA_TZ),
        nullable=False,
    )

    user = db.relationship('User', backref=db.backref('mp_account', uselist=False, cascade='all, delete-orphan'))

class Party(db.Model):
    id = db.Column(db.Integer, primary_key=True)
    name = db.Column(db.String(120), nullable=False)
    party_code = db.Column(db.String(6), unique=True, nullable=False)
    created_at = db.Column(db.DateTime, default=lambda: datetime.now(Config.BRASILIA_TZ))
    user_id = db.Column(db.Integer, db.ForeignKey('user.id'), nullable=False)
    guests = db.relationship('Guest', backref='party', lazy=True, cascade="all, delete-orphan")
    logo_filename = db.Column(db.String(255), nullable=True)
    shareable_link_id = db.Column(db.String(16), unique=True, nullable=False)
    public_description = db.Column(db.Text, nullable=True)
    show_guest_count = db.Column(db.Boolean, nullable=False, default=True)
    share_code = db.Column(db.String(8), unique=True, nullable=False)
    ticket_price = db.Column(db.Float, default=0.0, nullable=False)
    allow_public_purchase = db.Column(db.Boolean, default=False, nullable=False)
    location = db.Column(db.String(255), nullable=True)
    event_date = db.Column(db.Date, nullable=True)
    event_time = db.Column(db.Time, nullable=True)
    invite_font = db.Column(db.String(100), nullable=False, default='Montserrat-Regular')

    @property
    def formatted_date(self):
        if self.event_date:
            return self.event_date.strftime('%d/%m/%Y')
        return None

    @property
    def formatted_time(self):
        if self.event_time:
            return self.event_time.strftime('%H:%M')
        return None

class Guest(db.Model):
    __tablename__ = 'guest'
    id = db.Column(db.Integer, primary_key=True)
    name = db.Column(db.String(100), nullable=False)
    qr_hash = db.Column(db.String(64), unique=True, nullable=False)
    entered = db.Column(db.Boolean, default=False, nullable=False)
    check_in_time = db.Column(db.DateTime, nullable=True)
    party_id = db.Column(db.Integer, db.ForeignKey('party.id'), nullable=False)
    added_by_user_id = db.Column(db.Integer, db.ForeignKey('user.id'), nullable=False)
    adder = db.relationship('User', foreign_keys=[added_by_user_id], backref='added_guests')
    payment_status = db.Column(db.String(30), default='not_applicable', nullable=False)
    payment_provider = db.Column(db.String(30), default='mercadopago', server_default='abacatepay', nullable=False)
    payment_charge_id = db.Column(db.String(120), unique=True, nullable=True)
    payment_token = db.Column(db.String(64), unique=True, nullable=True, index=True)
    pix_qr_code_filename = db.Column(db.String(255), nullable=True)
    pix_emv_code = db.Column(db.Text, nullable=True)
    pix_created_at = db.Column(db.DateTime, nullable=True)
    pix_expires_at = db.Column(db.DateTime(timezone=True), nullable=True)
    payment_ticket_url = db.Column(db.String(512), nullable=True)
    payment_idempotency_key = db.Column(db.String(64), nullable=True)
    purchase_link_id = db.Column(db.String(64), unique=True, nullable=True)
    purchased_by_user_id = db.Column(db.Integer, db.ForeignKey('user.id'), nullable=True)
    purchaser = db.relationship('User', foreign_keys=[purchased_by_user_id], backref='purchased_tickets')
    purchase_price = db.Column(db.Float, nullable=True)

    @property
    def qr_image_url(self):
        # Adjusted for Blueprint 'party'
        return url_for('party.serve_qr_code', qr_hash=self.qr_hash)

    @property
    def pix_qr_code_url(self):
        if self.pix_qr_code_filename:
            import os, base64
            from flask import current_app
            base_dir = current_app.config.get('STORAGE_BASE_PATH') or Config.STORAGE_BASE_PATH
            local_path = os.path.join(
                base_dir,
                Config.PAYMENT_QRCODES_FOLDER_NAME,
                os.path.basename(self.pix_qr_code_filename),
            )
            if os.path.isfile(local_path):
                with open(local_path, 'rb') as f:
                    encoded = base64.b64encode(f.read()).decode('ascii')
                return f"data:image/png;base64,{encoded}"
            # Generate presigned URL from S3
            from app.services.storage import get_storage_service
            storage = get_storage_service()
            key = f"{Config.PAYMENT_QRCODES_FOLDER_NAME}/{self.pix_qr_code_filename}"
            return storage.get_presigned_url(key, expiration=3600)
        return None

    def get_check_in_time_str(self):
        if self.check_in_time:
            return self.check_in_time.astimezone(Config.BRASILIA_TZ).strftime('%d/%m/%Y %H:%M:%S')
        return "N/A"

@login_manager.user_loader
def load_user(user_id):
    try:
        return db.session.get(User, int(user_id))
    except (TypeError, ValueError):
        # Cookie de sessão corrompido/manipulado não deve gerar erro 500.
        return None
