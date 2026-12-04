from flask import Blueprint, render_template, redirect, url_for, flash, request
from flask_login import login_user, logout_user, login_required, current_user
from app.models import User
from app.extensions import db
from app.services.ratelimit import login_limiter, signup_limiter, rate_limit_allows
from app.views import safe_redirect_target

bp = Blueprint('auth', __name__)

@bp.route('/login', methods=['GET', 'POST'])
def login():
    if current_user.is_authenticated:
        return redirect(url_for('main.dashboard'))

    next_page = request.args.get('next')

    if request.method == 'POST':
        if not rate_limit_allows(login_limiter):
            flash('Muitas tentativas de login. Aguarde alguns minutos e tente novamente.', 'danger')
            return render_template('login.html'), 429

        email = (request.form.get('email') or '').strip().lower()
        password = request.form.get('password') or ''
        user = User.query.filter_by(email=email).first()
        if user and password and user.check_password(password):
            login_user(user, remember=True)
            return redirect(safe_redirect_target(next_page, url_for('main.dashboard')))
        flash('Email ou senha inválidos.', 'danger')
    return render_template('login.html')

@bp.route('/signup', methods=['GET', 'POST'])
def signup():
    if current_user.is_authenticated:
        return redirect(url_for('main.dashboard'))

    next_page = request.args.get('next')

    if request.method == 'POST':
        if not rate_limit_allows(signup_limiter):
            flash('Muitas tentativas de cadastro. Aguarde alguns minutos e tente novamente.', 'danger')
            return render_template('signup.html'), 429

        username = (request.form.get('username') or '').strip()
        email = (request.form.get('email') or '').strip().lower()
        password = request.form.get('password') or ''

        if not username or not email or len(password) < 8:
            flash('Informe usuário, email e uma senha com pelo menos 8 caracteres.', 'danger')
            return redirect(url_for('auth.signup', next=next_page))
        if len(username) > 80 or len(email) > 120:
            flash('Usuário ou email muito longo.', 'danger')
            return redirect(url_for('auth.signup', next=next_page))

        if User.query.filter_by(username=username).first():
            flash('Este nome de usuário já existe.', 'danger')
            return redirect(url_for('auth.signup', next=next_page))

        if User.query.filter_by(email=email).first():
            flash('Este email já está em uso.', 'danger')
            return redirect(url_for('auth.signup', next=next_page))

        new_user = User(username=username, email=email)
        new_user.set_password(password)
        db.session.add(new_user)
        db.session.commit()

        login_user(new_user)
        flash('Conta criada com sucesso!', 'success')
        return redirect(safe_redirect_target(next_page, url_for('main.dashboard')))
    return render_template('signup.html')

@bp.route('/logout')
@login_required
def logout():
    logout_user()
    return redirect(url_for('main.landing'))
