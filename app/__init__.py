from datetime import datetime
from dotenv import load_dotenv
load_dotenv()

from flask import Flask, request
from flask_login import current_user
from werkzeug.middleware.proxy_fix import ProxyFix
from app.config import Config
from app.extensions import db, login_manager, migrate, csrf
from app.utils import generate_google_maps_url

# Endpoints/rotas que carregam tokens de pagamento, ingressos ou dados pessoais
# e por isso nunca devem ser armazenados em cache (navegador/CDN/proxy).
_NO_STORE_PREFIXES = (
    '/payment/',
    '/show_ticket_payment/',
    '/buy_ticket/',
    '/party/qr/',
    '/party/api/',
    '/integrations/',
    '/my_invitations',
    '/complete_profile',
    '/scanner',
    '/dashboard',
)

_SECRET_KEY_ERROR = (
    "SECRET_KEY não configurada. Defina uma chave forte (ex.: openssl rand -hex 32) "
    "antes de iniciar a aplicação; sem ela as sessões não podem ser assinadas com segurança."
)


def create_app(config_class=Config):
    app = Flask(__name__)
    app.config.from_object(config_class)

    # Fail-closed: nunca iniciar em produção sem chave de assinatura de sessão.
    if not app.config.get('TESTING') and not app.config.get('SECRET_KEY'):
        raise RuntimeError(_SECRET_KEY_ERROR)

    trust_proxies = int(app.config.get('TRUST_PROXY_COUNT') or 0)
    if trust_proxies > 0:
        app.wsgi_app = ProxyFix(
            app.wsgi_app,
            x_for=trust_proxies,
            x_proto=trust_proxies,
            x_host=trust_proxies,
        )

    # Initialize Extensions
    db.init_app(app)
    migrate.init_app(app, db)
    csrf.init_app(app)
    login_manager.init_app(app)
    login_manager.login_view = 'auth.login'
    login_manager.login_message = "Por favor, faça login para acessar esta página."
    login_manager.login_message_category = "info"
    login_manager.session_protection = 'strong'

    @app.after_request
    def set_security_headers(response):
        response.headers.setdefault('X-Content-Type-Options', 'nosniff')
        response.headers.setdefault('X-Frame-Options', 'DENY')
        response.headers.setdefault('Referrer-Policy', 'strict-origin-when-cross-origin')
        response.headers.setdefault('Permissions-Policy', 'camera=(self), microphone=(), geolocation=()')
        response.headers.setdefault('X-Permitted-Cross-Domain-Policies', 'none')
        response.headers.setdefault('Cross-Origin-Opener-Policy', 'same-origin')
        if request.is_secure:
            response.headers.setdefault(
                'Strict-Transport-Security',
                'max-age=31536000; includeSubDomains',
            )

        if request.endpoint != 'static':
            sensitive_path = request.path.startswith(_NO_STORE_PREFIXES)
            if sensitive_path or current_user.is_authenticated:
                response.headers.setdefault('Cache-Control', 'no-store, max-age=0')
                response.headers.setdefault('Pragma', 'no-cache')
        response.headers.setdefault(
            'Content-Security-Policy',
            "default-src 'self'; "
            "script-src 'self' 'unsafe-inline' https://cdn.tailwindcss.com https://unpkg.com "
            "https://cdn.jsdelivr.net https://cdnjs.cloudflare.com; "
            "style-src 'self' 'unsafe-inline' https://cdnjs.cloudflare.com https://api.fontshare.com https://fonts.googleapis.com; "
            "img-src 'self' data: blob: https:; "
            "font-src 'self' data: https://cdnjs.cloudflare.com https://cdn.fontshare.com https://fonts.gstatic.com; "
            "connect-src 'self'; media-src 'self' blob:; worker-src 'self' blob:; "
            "frame-ancestors 'none'; base-uri 'self'; form-action 'self'; object-src 'none'"
        )
        return response

    # Context Processors
    @app.context_processor
    def inject_current_year():
        return {'current_year': datetime.now(Config.BRASILIA_TZ).year, 'generate_google_maps_url': generate_google_maps_url}

    # Register Blueprints
    from app.views import auth, main, party, payment, public
    app.register_blueprint(auth.bp, url_prefix='/auth')
    app.register_blueprint(main.bp) # Main routes like /dashboard on root
    app.register_blueprint(party.bp, url_prefix='/party')
    app.register_blueprint(payment.bp) # Payment routes often need root access or specific paths
    app.register_blueprint(public.bp) # Public routes like /p/

    # Ensure storage directories exist
    import os
    if not os.path.exists(app.config['STORAGE_BASE_PATH']):
        os.makedirs(app.config['STORAGE_BASE_PATH'])
    if not os.path.exists(app.config['PARTY_LOGOS_SAVE_PATH']):
        os.makedirs(app.config['PARTY_LOGOS_SAVE_PATH'])
    if not os.path.exists(app.config['PAYMENT_QRCODES_SAVE_PATH']):
        os.makedirs(app.config['PAYMENT_QRCODES_SAVE_PATH'])
    
    # Instance folder
    if not os.path.exists(os.path.join(app.instance_path)):
         try:
             os.makedirs(app.instance_path)
         except OSError:
             pass

    return app
