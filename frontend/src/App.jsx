import GalleryPage from './pages/GalleryPage';
import FavoritesPage from './pages/FavoritesPage';
import RecommendedPage from './pages/RecommendedPage';
import AdminPage from './pages/AdminPage';
import GalleryDetailPage from './pages/GalleryDetailPage';
import { ErrorBoundary } from './components/ErrorBoundary';
import { BrowserRouter, NavLink, Route, Routes, Link, useLocation } from 'react-router-dom';
import { Heart, LayoutGrid, Sparkles } from 'lucide-react';
import { t } from './shared/i18n';
import { panelSearch } from './shared/galleryQuery';
import PreferencesProvider from './components/PreferencesProvider';
import SettingsMenu from './components/SettingsMenu';

function NotFoundPage() {
  return (
    <div className="flex flex-col items-center justify-center py-24 text-center">
      <p className="text-6xl font-bold text-gray-700 mb-2">404</p>
      <p className="text-sm text-gray-500 mb-4">{t('notFound.subtitle')}</p>
      <Link
        to="/"
        className="px-4 py-2 rounded-lg bg-blue-600 hover:bg-blue-500 text-white text-sm font-medium transition-colors"
      >
        {t('notFound.back')}
      </Link>
    </div>
  );
}

const NAV_LINK_CLS = ({ isActive }) =>
  `px-3 py-1.5 rounded-lg text-sm font-medium transition-colors flex items-center gap-1.5 ${isActive ? 'bg-white/10 text-white' : 'text-gray-400 hover:text-white hover:bg-white/5'
  }`;

const PANELS = [
  { to: '/', label: 'Gallery', Icon: LayoutGrid },
  { to: '/recommended', label: 'For You', Icon: Sparkles },
  { to: '/favorites', label: 'Favorites', Icon: Heart },
];

// Panel links carry the current panel's filters (see panelSearch).
function PanelLinks() {
  const { pathname, search } = useLocation();
  const carried = panelSearch(pathname, search);
  return PANELS.map(({ to, label, Icon }) => (
    <NavLink key={to} to={{ pathname: to, search: carried }} end={to === '/'} className={NAV_LINK_CLS}>
      <Icon size={13} />
      {label}
    </NavLink>
  ));
}

function App() {
  return (
    <PreferencesProvider>
    <BrowserRouter>
      <div className="min-h-screen bg-zinc-950 text-gray-100 flex flex-col">
        {/* Nav */}
        <header className="sticky top-0 z-40 border-b border-white/10 bg-zinc-950/80 backdrop-blur-md">
          <div className="max-w-screen-2xl mx-auto px-4 h-12 flex items-center justify-between">
            <span className="font-bold tracking-tight text-white">{t('site.title')}</span>
            <div className="flex items-center gap-1">
              <nav className="flex gap-1">
                <PanelLinks />
                <NavLink
                  to="/admin"
                  className={({ isActive }) =>
                    `px-3 py-1.5 rounded-lg text-sm font-medium transition-colors ${isActive ? 'bg-white/10 text-white' : 'text-gray-400 hover:text-white hover:bg-white/5'
                    }`
                  }
                >
                  Admin
                </NavLink>
              </nav>
              <SettingsMenu />
            </div>
          </div>
        </header>

        {/* Main */}
        <main className="flex-1 max-w-screen-2xl mx-auto w-full px-4 pt-4">
          <ErrorBoundary>
            <Routes>
              <Route path="/" element={<GalleryPage key="gallery" />} />
              <Route path="/gallery/:gid" element={<GalleryDetailPage />} />
              <Route path="/recommended" element={<RecommendedPage key="recommended" />} />
              <Route path="/favorites" element={<FavoritesPage key="favorites" />} />
              <Route path="/admin" element={<AdminPage />} />
              <Route path="*" element={<NotFoundPage />} />
            </Routes>
          </ErrorBoundary>
        </main>
      </div>
    </BrowserRouter>
    </PreferencesProvider>
  );
}

export default App;
