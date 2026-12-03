import os
import pytz

class Config:
    SECRET_KEY = os.environ.get('SECRET_KEY')
    PAYMENT_PROVIDER = os.environ.get('PAYMENT_PROVIDER', 'mercadopago').strip().lower()
    ABACATE_API_KEY = os.environ.get('ABACATE_API_KEY')
    ABACATE_WEBHOOK_SECRET = os.environ.get('ABACATE_WEBHOOK_SECRET')

    # --- Mercado Pago (Pix + OAuth Marketplace) ---
    MERCADOPAGO_CLIENT_ID = os.environ.get('MERCADOPAGO_CLIENT_ID')
    MERCADOPAGO_CLIENT_SECRET = os.environ.get('MERCADOPAGO_CLIENT_SECRET')
    MERCADOPAGO_REDIRECT_URI = os.environ.get('MERCADOPAGO_REDIRECT_URI')
    MERCADOPAGO_WEBHOOK_SECRET = os.environ.get('MERCADOPAGO_WEBHOOK_SECRET')
    MERCADOPAGO_PKCE_ENABLED = os.environ.get('MERCADOPAGO_PKCE_ENABLED', 'true').lower() == 'true'
    MERCADOPAGO_TEST_MODE = os.environ.get('MERCADOPAGO_TEST_MODE', 'false').lower() == 'true'
    MERCADOPAGO_PLATFORM_FEE_PERCENT = float(os.environ.get('MERCADOPAGO_PLATFORM_FEE_PERCENT', '0.0') or 0.0)
    MERCADOPAGO_PIX_EXPIRATION_MINUTES = max(
        30,
        min(43200, int(os.environ.get('MERCADOPAGO_PIX_EXPIRATION_MINUTES', '60') or 60)),
    )
    MERCADOPAGO_WEBHOOK_TOLERANCE_SECONDS = int(
        os.environ.get('MERCADOPAGO_WEBHOOK_TOLERANCE_SECONDS', '300') or 300
    )
    TOKEN_ENCRYPTION_KEY = os.environ.get('TOKEN_ENCRYPTION_KEY')
    TRUST_PROXY_COUNT = int(os.environ.get('TRUST_PROXY_COUNT', '1') or 0)

    # --- Hardening de sessão e requisições ---
    MAX_CONTENT_LENGTH = 10 * 1024 * 1024  # 10 MB
    SESSION_COOKIE_HTTPONLY = True
    SESSION_COOKIE_SAMESITE = 'Lax'
    SESSION_COOKIE_SECURE = os.environ.get('SESSION_COOKIE_SECURE', 'False').lower() == 'true'
    REMEMBER_COOKIE_HTTPONLY = True
    REMEMBER_COOKIE_SAMESITE = 'Lax'
    REMEMBER_COOKIE_SECURE = SESSION_COOKIE_SECURE
    WTF_CSRF_TIME_LIMIT = None

    # Fontes permitidas para geração de convites (evita path traversal)
    INVITE_FONTS = [
        'Birthstone-Regular', 'Ephesis-Regular', 'Montserrat-Regular',
        'Radley-Regular', 'BebasNeue-Regular', 'Cinzel-Regular',
        'JosefinSans-Regular'
    ]
    
    # --- Configuração do Caminho de Armazenamento Persistente ---
    basedir = os.path.abspath(os.path.dirname(os.path.dirname(__file__)))
    STORAGE_BASE_PATH = os.environ.get("STORAGE_BASE_PATH") or os.path.join(os.getcwd(), "persistent_storage")
    if not STORAGE_BASE_PATH:
        STORAGE_BASE_PATH = os.path.join(basedir, 'data')

    PARTY_LOGOS_FOLDER_NAME = 'party_logos'
    PAYMENT_QRCODES_FOLDER_NAME = 'payment_qrcodes'
    PARTY_LOGOS_SAVE_PATH = os.path.join(STORAGE_BASE_PATH, PARTY_LOGOS_FOLDER_NAME)
    PAYMENT_QRCODES_SAVE_PATH = os.path.join(STORAGE_BASE_PATH, PAYMENT_QRCODES_FOLDER_NAME)
    
    FONT_PATH = os.path.join(basedir, "app", "static", "fonts", "Montserrat-Regular.ttf")
    BRASILIA_TZ = pytz.timezone('America/Sao_Paulo')
    ALLOWED_EXTENSIONS = {'png', 'jpg', 'jpeg', 'gif'}

    # Database
    DATABASE_URL = os.environ.get('DATABASE_URL')
    if DATABASE_URL and DATABASE_URL.startswith("postgres://"):
        DATABASE_URL = DATABASE_URL.replace("postgres://", "postgresql://", 1)
    
    SQLALCHEMY_DATABASE_URI = DATABASE_URL
    SQLALCHEMY_TRACK_MODIFICATIONS = False

    # Backblaze B2 Configuration
    B2_KEY_ID = os.environ.get('B2_KEY_ID')
    B2_APP_KEY = os.environ.get('B2_APP_KEY')
    B2_BUCKET_NAME = os.environ.get('B2_BUCKET_NAME')
    B2_ENDPOINT_URL = os.environ.get('B2_ENDPOINT_URL')
