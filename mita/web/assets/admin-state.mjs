import {useState, useLayoutEffect, useRef} from './vendor/hooks.mjs';
import {QueryClient, isCancelledError, useMutation} from './vendor/query.mjs';

// One cache per panel. A write must never reuse a read started before the write.
export function createStateLoader(read, apply) {
  const client = new QueryClient();
  const queryKey = ['admin', 'state'];
  let current;
  return function load({fresh = false} = {}) {
    if (current && !fresh) return current;
    if (current) client.cancelQueries({queryKey});
    const request = client.fetchQuery({
      queryKey, queryFn: ({signal}) => read(signal),
      retry: false, gcTime: Infinity, structuralSharing: false,
    }).then(data => {
      if (request !== current) return current;
      apply(data);
    }, error => {
      if (isCancelledError(error) && request !== current) return current;
      throw error;
    }).finally(() => {
      if (request === current) current = null;
    });
    current = request;
    return request;
  };
}

// Keep credentials out of the mutation cache after each action. The ref also
// guards two submits before the pending state has rendered.
export function usePanelAction(services) {
  const [client] = useState(() => new QueryClient());
  const running = useRef(false);
  const mounted = useRef(true);
  useLayoutEffect(() => () => { mounted.current = false; }, []);
  const {mutateAsync, reset, isPending, variables} = useMutation({
    mutationFn: ({task}) => task(), retry: false, gcTime: 0,
  }, client);

  async function run(key, task) {
    if (running.current || !mounted.current) return null;
    running.current = true;
    try {
      const result = await mutateAsync({key, task});
      return mounted.current ? (result ?? true) : null;
    } catch (error) {
      services.toast(error.message || String(error), 'error');
      return null;
    } finally {
      running.current = false;
      reset();
    }
  }
  return {run, busy: isPending ? variables.key : ''};
}
