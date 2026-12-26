import { Component, StrictMode, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import "./index.css";
import { App } from "./App";

class ErrorBoundary extends Component<{ children: ReactNode }, { hasError: boolean; message: string }> {
  state = { hasError: false, message: "" };

  static getDerivedStateFromError(error: unknown) {
    return {
      hasError: true,
      message: error instanceof Error ? error.message : String(error),
    };
  }

  componentDidCatch(error: unknown) {
    console.error("Unhandled UI error:", error);
  }

  render() {
    if (this.state.hasError) {
      return (
        <main className="min-h-screen flex items-center justify-center bg-[#0A0B0D] p-6 text-[#F1F3F6]">
          <div className="max-w-md space-y-3 rounded-lg border border-[#2C3240] bg-[#111316] p-5 text-center">
            <h1 className="text-[15px] font-semibold">界面发生异常</h1>
            <p className="text-[12px] text-[#98A1B0] break-words">
              {this.state.message || "渲染过程中出现未捕获错误"}
            </p>
            <button
              type="button"
              onClick={() => window.location.reload()}
              className="rounded-md border border-[#363D4C] bg-[#1D222B] px-3 py-1.5 text-[12px] font-medium text-[#F1F3F6] hover:bg-[#272D38] cursor-pointer"
            >
              重新加载页面
            </button>
          </div>
        </main>
      );
    }
    return this.props.children;
  }
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <ErrorBoundary>
      <App />
    </ErrorBoundary>
  </StrictMode>
);
