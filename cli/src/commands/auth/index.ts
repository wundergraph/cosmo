import { Command } from 'commander';
import { BaseCommandOptions } from '../../core/types/types.js';
import Whoami from './commands/whoami.js';
import Login from './commands/login.js';
import Logout from './commands/logout.js';
import Token from './commands/token.js';
import { checkAuth } from './utils.js';

export default (opts: BaseCommandOptions) => {
  const schema = new Command('auth');
  schema.description('Provides commands for authentication.');
  schema.addCommand(Whoami(opts));
  schema.addCommand(Login(opts));
  schema.addCommand(Logout(opts));
  schema.addCommand(Token(opts));

  schema.hook('preAction', async (thisCmd) => {
    // `token` checks the login itself, because it prints nothing but the token to stdout.
    if (['login', 'token'].includes(thisCmd.args[0])) {
      return;
    }
    await checkAuth();
  });

  return schema;
};
