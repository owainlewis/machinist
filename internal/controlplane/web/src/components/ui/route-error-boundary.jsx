import React, { Component } from "react";
import { ErrorBanner } from "@/components/ui/error-banner";

// RouteErrorBoundary catches failed lazy route chunk loads (for example after
// a control-plane deploy rotates asset hashes) so navigation and sign-out stay
// usable and the user gets a one-click reload recovery action.
export class RouteErrorBoundary extends Component {
  constructor(props) {
    super(props);
    this.state = { failed: false };
  }

  static getDerivedStateFromError() {
    return { failed: true };
  }

  componentDidUpdate(prevProps) {
    if (this.state.failed && prevProps.resetKey !== this.props.resetKey) {
      this.setState({ failed: false });
    }
  }

  render() {
    if (this.state.failed) {
      const reload = this.props.onReload || (() => window.location.reload());
      return <div className="page">
        <ErrorBanner
          message="This page could not be loaded. Machinist may have been updated in the background."
          onRetry={reload}
        />
      </div>;
    }
    return this.props.children;
  }
}
