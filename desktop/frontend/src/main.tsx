import { Component, StrictMode, type ErrorInfo, type ReactNode } from 'react';
import { createRoot } from 'react-dom/client';
import './index.css';
import App from './App';

class RootErrorBoundary extends Component<
  { children: ReactNode },
  { hasError: boolean; message: string }
> {
  constructor(props: { children: ReactNode }) {
    super(props);
    this.state = { hasError: false, message: '' };
  }

  static getDerivedStateFromError(error: unknown) {
    return {
      hasError: true,
      message: error instanceof Error ? error.message : String(error || '界面渲染异常'),
    };
  }

  componentDidCatch(error: unknown, info: ErrorInfo) {
    console.error('[Webuddy] root boundary caught render error:', error, info);
  }

  render() {
    if (this.state.hasError) {
      return (
        <div style={{ padding: 28, fontFamily: 'system-ui, sans-serif', color: '#1f2937' }}>
          <h2 style={{ fontSize: 18, marginBottom: 8 }}>Webuddy 界面遇到临时异常</h2>
          <p style={{ fontSize: 13, color: '#6b7280', marginBottom: 16 }}>
            后台任务仍在正常运行，不会受影响。{this.state.message ? `（${this.state.message}）` : ''}
          </p>
          <button
            type="button"
            onClick={() => this.setState({ hasError: false, message: '' })}
            style={{
              padding: '8px 14px',
              borderRadius: 8,
              border: '1px solid #d1d5db',
              background: '#ffffff',
              cursor: 'pointer',
              fontSize: 13,
            }}
          >
            重新恢复界面
          </button>
        </div>
      );
    }
    return this.props.children;
  }
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <RootErrorBoundary>
      <App />
    </RootErrorBoundary>
  </StrictMode>,
);
